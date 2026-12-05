package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/danielmaier42/claudeq/internal/schedule"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// Step states the queue shows as a chip of their own, so an incident does not
// read like any other wait.
const (
	stepNeedsInput      = "needs_input"
	stepFailed          = "failed"
	stepDiagnosisFailed = "diagnosis_failed"
	stepRetrying        = "retrying"
	stepHandler         = "handler"
	stepCanceling       = "canceling"
)

// stepHold says why a workflow job is not starting, and in one word what that
// is: a step waiting to retry or on an incident, a handler waiting for one, a
// job being canceled with its workflow.
func stepHold(t task.Task, st *store.State, tasks []task.Task) (schedule.Hold, string, bool) {
	if st == nil {
		return schedule.Hold{}, "", false
	}
	since := time.Now()
	if last, ok := st.LastRun(t.ID); ok {
		since = last
	}
	if st.StepCancelRequested(t.ID) {
		return schedule.Hold{Reason: "Canceled with its workflow; it leaves the queue on the next pass.", Since: since}, stepCanceling, true
	}
	if t.Recoverable {
		s, _ := st.Step(t.ID)
		if inc := s.Incident; inc != nil {
			reason := strings.TrimRight(strings.TrimSpace(inc.Reason), ".")
			what, state := "Needs input: "+reason, stepNeedsInput
			if inc.Kind != store.IncidentNeedsInput {
				what, state = fmt.Sprintf("Stopped after %d failed attempts: %s", inc.Failures, reason), stepFailed
			}
			switch {
			case inc.DiagnosisFailed():
				what += ". Its diagnosis failed"
				state = stepDiagnosisFailed
			case inc.DiagnosisTask != "" && inc.DiagnosisStatus == "":
				what += ". Diagnosis running"
			}
			return schedule.Hold{Reason: what + ". Resume with dispatchq step resume " + t.ID + ".", Since: inc.OpenedAt}, state, true
		}
		if s.RetryAt != nil {
			return schedule.Hold{
				Reason: fmt.Sprintf("Attempt %d failed; retrying at %s.", s.Attempt, s.RetryAt.Local().Format("15:04")),
				Since:  since,
			}, stepRetrying, true
		}
	}
	if t.OnIncident != "" {
		if _, waiting := st.PendingResume(t.ID); !waiting {
			name := t.OnIncident
			for _, q := range tasks {
				if q.ID == t.OnIncident {
					name = q.Name
				}
			}
			return schedule.Hold{Reason: "Runs when " + name + " needs attention.", Since: since}, stepHandler, true
		}
	}
	return schedule.Hold{}, "", false
}
