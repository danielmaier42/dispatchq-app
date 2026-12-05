package app

import (
	"errors"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

func recoverable(id string) task.Task {
	t := mk(id)
	t.Recoverable = true
	return t
}

func TestWorkflowJobsNeedTheirStep(t *testing.T) {
	s := openStore(t)
	if err := AddTask(s, recoverable("assign")); err != nil {
		t.Fatal(err)
	}
	if err := AddTask(s, mk("plain")); err != nil {
		t.Fatal(err)
	}
	review := mk("review")
	review.AfterSuccess = "assign"
	if err := AddTask(s, review); err != nil {
		t.Fatalf("a job after a queued step's success: %v", err)
	}
	diag := mk("diagnose")
	diag.OnIncident = "assign"
	if err := AddTask(s, diag); err != nil {
		t.Fatalf("a handler of a queued step: %v", err)
	}

	for _, c := range []struct {
		name string
		t    task.Task
		want error
	}{
		{"after an unknown job", func() task.Task { x := mk("x"); x.AfterSuccess = "nope"; return x }(), ErrUnknownDependency},
		{"handler of an unknown job", func() task.Task { x := mk("x"); x.OnIncident = "nope"; return x }(), ErrUnknownDependency},
		{"handler of a job that never opens an incident", func() task.Task { x := mk("x"); x.OnIncident = "plain"; return x }(), ErrInvalidDependency},
		{"a second handler of the same step", func() task.Task { x := mk("x"); x.OnIncident = "assign"; return x }(), ErrInvalidDependency},
	} {
		if err := AddTask(s, c.t); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
	}

	// A job that already ran is a fine thing to run after: it may have
	// succeeded and left the queue before the follow-up was queued.
	if err := s.AppendRun(store.Run{RunID: "r1", TaskID: "gone", Status: store.StatusSuccess}); err != nil {
		t.Fatal(err)
	}
	late := mk("late")
	late.AfterSuccess = "gone"
	if err := AddTask(s, late); err != nil {
		t.Fatalf("after a job in history: %v", err)
	}
}

func TestResumeStepClosesTheIncident(t *testing.T) {
	s := openStore(t)
	if err := AddTask(s, recoverable("assign")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeStep(s, "assign", "bob"); !errors.Is(err, ErrNoIncident) {
		t.Fatalf("resume without an incident: err = %v, want ErrNoIncident", err)
	}
	inc := &store.Incident{Number: 2, Kind: store.IncidentNeedsInput, Reason: "who reviews?"}
	if err := s.UpdateState(func(st *store.State) error {
		st.SetStep("assign", store.StepState{Failures: 1, Incident: inc, Incidents: 2})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	closed, err := ResumeStep(s, "assign", "  bob  ")
	if err != nil || closed.Number != 2 {
		t.Fatalf("ResumeStep = %+v, %v", closed, err)
	}
	st, _ := s.LoadState()
	step, _ := st.Step("assign")
	if step.Incident != nil || step.Resolved == nil || step.Resolved.Reason != "who reviews?" ||
		step.ResumeNote != "bob" || step.Failures != 0 || step.Incidents != 2 {
		t.Fatalf("step after resume = %+v", step)
	}
	if _, err := ResumeStep(s, "assign", ""); !errors.Is(err, ErrNoIncident) {
		t.Fatalf("a second resume of the same incident: err = %v, want ErrNoIncident", err)
	}
	if err := AddTask(s, mk("plain")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResumeStep(s, "plain", ""); !errors.Is(err, ErrNotStep) {
		t.Fatalf("resume a plain job: err = %v, want ErrNotStep", err)
	}
}

func TestStepViewAndCancel(t *testing.T) {
	s := openStore(t)
	if err := AddTask(s, recoverable("assign")); err != nil {
		t.Fatal(err)
	}
	review := mk("review")
	review.AfterSuccess = "assign"
	diag := mk("diagnose")
	diag.OnIncident = "assign"
	for _, x := range []task.Task{review, diag, mk("plain")} {
		if err := AddTask(s, x); err != nil {
			t.Fatal(err)
		}
	}
	v, err := Step(s, "assign")
	if err != nil || v.State != "pending" || v.Handler != "diagnose" || len(v.AfterSuccess) != 1 || v.AfterSuccess[0] != "review" {
		t.Fatalf("Step = %+v, %v", v, err)
	}
	if err := CancelStep(s, "plain", time.Now()); !errors.Is(err, ErrNotStep) {
		t.Fatalf("cancel a plain job: err = %v, want ErrNotStep", err)
	}
	if err := CancelStep(s, "assign", time.Now()); err != nil {
		t.Fatal(err)
	}
	if v, _ := Step(s, "assign"); v.State != "canceling" {
		t.Fatalf("state after cancel = %q, want canceling", v.State)
	}
}

func TestRequestInputNeedsARunAndAQuestion(t *testing.T) {
	s := openStore(t)
	now := time.Now()
	if err := RequestInput(s, "", "", "who?", now); err == nil {
		t.Fatal("asked outside a run")
	}
	if err := RequestInput(s, "assign", "run-1", "  ", now); err == nil {
		t.Fatal("asked nothing")
	}
	if err := RequestInput(s, "assign", "run-1", " who reviews? ", now); err != nil {
		t.Fatal(err)
	}
	st, _ := s.LoadState()
	if req, ok := st.InputRequested("assign"); !ok || req.Question != "who reviews?" || req.RunID != "run-1" {
		t.Fatalf("request = %+v, %v", req, ok)
	}
}
