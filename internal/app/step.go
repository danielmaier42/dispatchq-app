package app

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// checkWorkflowRefs vets the jobs t names as its workflow step, against the
// queue as it is about to be written. A job runs after the success of one that
// is queued or has run; it handles the incidents of a recoverable job that is
// queued, and only one job does that for a step, so one incident is never
// diagnosed or handed over twice. ran reports a job history knows.
func checkWorkflowRefs(cfg store.Config, t task.Task, ran func(string) (bool, error)) error {
	if id := t.AfterSuccess; id != "" {
		if i := indexOf(cfg.Tasks, id); i >= 0 {
			if cfg.Tasks[i].Trigger == task.TriggerCron {
				return fmt.Errorf("%w: job %q runs on a schedule, so it never succeeds once and for all", ErrInvalidDependency, id)
			}
		} else {
			ok, err := ran(id)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("%w %q: a job can only wait for one that already exists", ErrUnknownDependency, id)
			}
		}
	}
	if id := t.OnIncident; id != "" {
		i := indexOf(cfg.Tasks, id)
		if i < 0 {
			return fmt.Errorf("%w %q: a job can only handle the incidents of a recoverable job in the queue", ErrUnknownDependency, id)
		}
		if !cfg.Tasks[i].Recoverable {
			return fmt.Errorf("%w: job %q is not recoverable, so it never opens an incident", ErrInvalidDependency, id)
		}
		for _, q := range cfg.Tasks {
			if q.OnIncident == id {
				return fmt.Errorf("%w: job %q already handles the incidents of %q", ErrInvalidDependency, q.ID, id)
			}
		}
	}
	return nil
}

// ranInHistory answers whether history knows a job, reading it at most once.
func ranInHistory(s *store.Store) func(string) (bool, error) {
	var ran map[string]bool
	return func(id string) (bool, error) {
		if ran == nil {
			runs, err := s.Runs()
			if err != nil {
				return false, fmt.Errorf("read history: %w", err)
			}
			ran = make(map[string]bool, len(runs))
			for _, r := range runs {
				ran[r.TaskID] = true
			}
		}
		return ran[id], nil
	}
}

// ErrNoIncident reports a step that has nothing to resume.
var ErrNoIncident = errors.New("no open incident")

// ErrNotStep reports a job that is not a workflow step.
var ErrNotStep = errors.New("not a workflow step")

// StepView is what is known about one workflow step: its bookkeeping and the
// jobs waiting on it.
type StepView struct {
	Task task.Task `json:"task"`
	// State is one word for where the step stands: pending, retrying,
	// needs_input, failed, canceling.
	State string          `json:"state"`
	Step  store.StepState `json:"step"`
	// AfterSuccess lists the jobs that run once the step has succeeded.
	AfterSuccess []string `json:"after_success,omitempty"`
	// Handler is the job that handles its incidents, when one does.
	Handler string `json:"handler,omitempty"`
}

// Step reports a workflow step: a recoverable job, or any job others wait on
// to succeed.
func Step(s *store.Store, id string) (StepView, error) {
	cfg, err := s.LoadConfig()
	if err != nil {
		return StepView{}, err
	}
	i := indexOf(cfg.Tasks, id)
	if i < 0 {
		return StepView{}, fmt.Errorf("task %q not found", id)
	}
	st, err := s.LoadState()
	if err != nil {
		return StepView{}, err
	}
	v := StepView{Task: cfg.Tasks[i]}
	v.Step, _ = st.Step(id)
	for _, q := range cfg.Tasks {
		if q.AfterSuccess == id {
			v.AfterSuccess = append(v.AfterSuccess, q.ID)
		}
		if q.OnIncident == id {
			v.Handler = q.ID
		}
	}
	if !v.Task.Recoverable && len(v.AfterSuccess) == 0 && v.Handler == "" {
		return StepView{}, fmt.Errorf("task %q: %w", id, ErrNotStep)
	}
	v.State = stepStateWord(v.Step, st.StepCancelRequested(id))
	return v, nil
}

func stepStateWord(s store.StepState, canceling bool) string {
	switch {
	case canceling:
		return "canceling"
	case s.Incident != nil:
		return s.Incident.Kind
	case s.RetryAt != nil:
		return "retrying"
	default:
		return "pending"
	}
}

// ResumeStep closes a step's open incident so it runs again, handing note
// (the answer to its question, or what was fixed) to that run. Its failed
// attempts start over, and it continues its earlier session where it can.
func ResumeStep(s *store.Store, id, note string) (store.Incident, error) {
	cfg, err := s.LoadConfig()
	if err != nil {
		return store.Incident{}, err
	}
	i := indexOf(cfg.Tasks, id)
	if i < 0 {
		return store.Incident{}, fmt.Errorf("task %q not found", id)
	}
	if !cfg.Tasks[i].Recoverable {
		return store.Incident{}, fmt.Errorf("task %q is not recoverable: %w", id, ErrNotStep)
	}
	var closed store.Incident
	err = s.UpdateState(func(st *store.State) error {
		step, _ := st.Step(id)
		if step.Incident == nil {
			return fmt.Errorf("task %q: %w", id, ErrNoIncident)
		}
		closed = *step.Incident
		step.Resolved = step.Incident
		step.Incident = nil
		step.ResumeNote = strings.TrimSpace(note)
		step.Failures = 0
		step.RetryAt = nil
		st.SetStep(id, step)
		return nil
	})
	return closed, err
}

// CancelStep asks the daemon to take a workflow step out of the queue with
// every job waiting on it, stopping any of their runs in flight. It is carried
// out on the daemon's next pass.
func CancelStep(s *store.Store, id string, now time.Time) error {
	if _, err := Step(s, id); err != nil {
		return err
	}
	return s.UpdateState(func(st *store.State) error {
		st.RequestStepCancel(id, now)
		return nil
	})
}

// RequestInput records the question the run runID of task taskID asked. The
// run is recorded as needing input once it ends.
func RequestInput(s *store.Store, taskID, runID, question string, now time.Time) error {
	question = strings.TrimSpace(question)
	if question == "" {
		return fmt.Errorf("--question is required")
	}
	if taskID == "" || runID == "" {
		return fmt.Errorf("needs-input only works inside a dispatchq run")
	}
	return s.UpdateState(func(st *store.State) error {
		st.RequestInput(taskID, store.InputRequest{RunID: runID, Question: question, At: now})
		return nil
	})
}
