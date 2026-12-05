package api

import (
	"strings"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

func TestStepHoldSaysWhyAWorkflowJobWaits(t *testing.T) {
	step := task.Task{ID: "assign", Name: "Assign reviewer", Recoverable: true}
	handler := task.Task{ID: "diagnose", OnIncident: "assign"}
	tasks := []task.Task{step, handler}
	st := &store.State{}
	retry := time.Date(2026, 12, 5, 9, 2, 0, 0, time.Local)

	if _, _, ok := stepHold(step, st, tasks); ok {
		t.Fatal("a step with nothing to wait for is held")
	}
	if h, state, ok := stepHold(handler, st, tasks); !ok || state != stepHandler || !strings.Contains(h.Reason, "Runs when Assign reviewer needs attention") {
		t.Fatalf("handler hold = %+v, %v", h, ok)
	}

	st.SetStep("assign", store.StepState{Attempt: 1, Failures: 1, RetryAt: &retry})
	if h, state, ok := stepHold(step, st, tasks); !ok || state != stepRetrying || !strings.Contains(h.Reason, "retrying at 09:02") {
		t.Fatalf("retry hold = %+v, %v", h, ok)
	}

	st.SetStep("assign", store.StepState{Incident: &store.Incident{
		Number: 1, Kind: store.IncidentNeedsInput, Reason: "Who reviews PR 42?",
		DiagnosisTask: "diagnose", DiagnosisStatus: store.StatusFailed,
	}})
	h, state, ok := stepHold(step, st, tasks)
	if state != stepDiagnosisFailed {
		t.Fatalf("incident state = %q, want %q", state, stepDiagnosisFailed)
	}
	for _, want := range []string{"Needs input: Who reviews PR 42?", "Its diagnosis failed", "dispatchq step resume assign"} {
		if !ok || !strings.Contains(h.Reason, want) {
			t.Fatalf("incident hold = %q, want %q", h.Reason, want)
		}
	}

	st.RequestStepCancel("assign", time.Now())
	if h, _, ok := stepHold(handler, st, tasks); ok && strings.Contains(h.Reason, "Canceled") {
		t.Fatalf("the handler reads as canceled itself: %q", h.Reason)
	}
	if h, state, ok := stepHold(step, st, tasks); !ok || state != stepCanceling || !strings.Contains(h.Reason, "Canceled with its workflow") {
		t.Fatalf("cancel hold = %+v, %v", h, ok)
	}
}
