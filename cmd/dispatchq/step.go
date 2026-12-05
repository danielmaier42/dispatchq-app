package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/danielmaier42/claudeq/internal/app"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// workflowOpts are the flags that put a new job into an outcome-dependent
// workflow. They are never inherited from the calling task: a follow-up of a
// recoverable step is not a step itself unless it says so.
type workflowOpts struct {
	recoverable  bool
	maxAttempts  int
	afterSuccess string
	onIncident   string
}

func (w *workflowOpts) register(fs *flag.FlagSet) {
	fs.BoolVar(&w.recoverable, "recoverable", false, "keep the job on failure: retry it, then wait with an open incident until dispatchq step resume")
	fs.IntVar(&w.maxAttempts, "max-attempts", 0, "failed runs before an incident opens (implies --recoverable; default 1)")
	fs.StringVar(&w.afterSuccess, "after-success", "", "run once this job has succeeded; dropped if it is canceled or deleted instead")
	fs.StringVar(&w.onIncident, "on-incident", "", "run once for every incident of this recoverable job, to diagnose it and ask for input")
}

func (w workflowOpts) apply(t *task.Task) {
	t.Recoverable = w.recoverable || w.maxAttempts > 0
	t.MaxAttempts = w.maxAttempts
	t.AfterSuccess = strings.TrimSpace(w.afterSuccess)
	t.OnIncident = strings.TrimSpace(w.onIncident)
}

// cmdNeedsInput records that the calling run cannot go on without an answer.
// The run is recorded as needing input once it ends; a recoverable step then
// opens an incident and its handler is started.
func cmdNeedsInput(st *store.Store, args []string) error {
	fs := flag.NewFlagSet("needs-input", flag.ContinueOnError)
	question := fs.String("question", "", "the one concrete question only a person can answer (required)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	src := callingRun()
	if err := app.RequestInput(st, os.Getenv(executor.EnvTaskID), src.runID, *question, time.Now()); err != nil {
		return err
	}
	fmt.Println("recorded the question; end the run now and name the question in your final message")
	return nil
}

// cmdStep inspects, resumes or cancels a workflow step.
func cmdStep(st *store.Store, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: dispatchq step show|resume|cancel ID")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "show":
		fs := flag.NewFlagSet("step show", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print the step as JSON")
		id, err := parseStepID(fs, rest)
		if err != nil {
			return err
		}
		v, err := app.Step(st, id)
		if err != nil {
			return err
		}
		if *asJSON {
			return printJSON(v)
		}
		printStep(v)
		return nil
	case "resume":
		fs := flag.NewFlagSet("step resume", flag.ContinueOnError)
		note := fs.String("note", "", "the answer to the step's question, or what was fixed; handed to its next run")
		id, err := parseStepID(fs, rest)
		if err != nil {
			return err
		}
		inc, err := app.ResumeStep(st, id, *note)
		if err != nil {
			return err
		}
		fmt.Printf("resumed %q after incident %d; it runs again with the next pass\n", id, inc.Number)
		return nil
	case "cancel":
		fs := flag.NewFlagSet("step cancel", flag.ContinueOnError)
		id, err := parseStepID(fs, rest)
		if err != nil {
			return err
		}
		if err := app.CancelStep(st, id, time.Now()); err != nil {
			return err
		}
		fmt.Printf("canceling %q: the daemon takes it and every job waiting on it out of the queue on its next pass\n", id)
		return nil
	default:
		return fmt.Errorf("unknown step command %q (want show, resume or cancel)", sub)
	}
}

// parseStepID parses a step subcommand's flags, which may come before or
// after its id.
func parseStepID(fs *flag.FlagSet, args []string) (string, error) {
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return "", fmt.Errorf("expected exactly one task id")
	}
	if id == "" {
		return "", fmt.Errorf("expected exactly one task id")
	}
	return id, nil
}

func printStep(v app.StepView) {
	fmt.Printf("step:      %s (%s)\n", v.Task.ID, v.Task.Name)
	fmt.Printf("state:     %s\n", v.State)
	fmt.Printf("attempts:  %d run(s), %d failed of at most %d\n", v.Step.Attempt, v.Step.Failures, v.Task.Attempts())
	if v.Step.RetryAt != nil {
		fmt.Printf("retry at:  %s\n", v.Step.RetryAt.Local().Format(time.RFC3339))
	}
	if inc := v.Step.Incident; inc != nil {
		fmt.Printf("incident:  #%d %s since %s\n", inc.Number, inc.Kind, inc.OpenedAt.Local().Format(time.RFC3339))
		fmt.Printf("reason:    %s\n", inc.Reason)
		fmt.Printf("run:       %s\n", inc.RunID)
		switch {
		case inc.DiagnosisTask == "":
			fmt.Println("diagnosis: not started")
		case inc.DiagnosisStatus == "":
			fmt.Printf("diagnosis: %s running\n", inc.DiagnosisTask)
		default:
			fmt.Printf("diagnosis: %s %s", inc.DiagnosisTask, inc.DiagnosisStatus)
			if inc.DiagnosisError != "" {
				fmt.Printf(" (%s)", inc.DiagnosisError)
			}
			fmt.Println()
		}
	}
	if len(v.AfterSuccess) > 0 {
		fmt.Printf("then:      %s\n", strings.Join(v.AfterSuccess, ", "))
	}
	if v.Handler != "" {
		fmt.Printf("handler:   %s\n", v.Handler)
	}
}
