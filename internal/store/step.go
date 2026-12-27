package store

import "time"

// Incident kinds: why a recoverable workflow step stopped and waits for
// someone.
const (
	// IncidentNeedsInput is a run that said it cannot go on without an answer
	// only a person has (`dispatchq needs-input`).
	IncidentNeedsInput = "needs_input"
	// IncidentFailed is a step whose runs kept failing until its attempts were
	// used up, or that hit a problem no retry fixes (a login).
	IncidentFailed = "failed"
)

// Incident is one episode of a recoverable step waiting for someone. It stays
// open until the step is resumed or canceled; while it is open the step does
// not run again and its handler runs for it once.
type Incident struct {
	// Number counts the step's incidents, from 1. A handler runs once per
	// number, which is what keeps one unresolved incident from being diagnosed
	// or handed over twice.
	Number int `json:"number"`
	// Kind is IncidentNeedsInput or IncidentFailed.
	Kind string `json:"kind"`
	// Reason is the question the run asked, or why it failed.
	Reason string `json:"reason"`
	// RunID is the run that opened the incident.
	RunID string `json:"run_id"`
	// OpenedAt is when that run ended.
	OpenedAt time.Time `json:"opened_at"`
	// Failures is how many failed runs led up to the incident.
	Failures int `json:"failures,omitempty"`

	// DiagnosisTask is the handler job that took the incident on. It is set
	// when the handler starts, so a second start never happens for it.
	DiagnosisTask string `json:"diagnosis_task,omitempty"`
	// DiagnosisStartedAt is when it started.
	DiagnosisStartedAt *time.Time `json:"diagnosis_started_at,omitempty"`
	// DiagnosisRunID is the handler's latest run for the incident.
	DiagnosisRunID string `json:"diagnosis_run_id,omitempty"`
	// DiagnosisStatus is how that run ended; empty while it has not.
	DiagnosisStatus RunStatus `json:"diagnosis_status,omitempty"`
	// DiagnosisError is what went wrong when it did not succeed.
	DiagnosisError string `json:"diagnosis_error,omitempty"`
	// WorkflowID is the workflow of the run that opened the incident, which
	// the handler's run joins.
	WorkflowID string `json:"workflow_id,omitempty"`
	// Notified is set once the operator has been told about the incident
	// directly: when the step has no handler, or its handler did not take the
	// incident on in time.
	Notified bool `json:"notified,omitempty"`
}

// DiagnosisFailed reports a handler run that ended without success: the
// incident is still open and nobody has been asked.
func (i Incident) DiagnosisFailed() bool {
	return i.DiagnosisStatus != "" && i.DiagnosisStatus != StatusSuccess
}

// StepState is the bookkeeping of one recoverable workflow step, kept across
// attempts and daemon restarts.
type StepState struct {
	// Attempt counts the step's runs so far, from 1.
	Attempt int `json:"attempt,omitempty"`
	// Failures counts the failed runs since the step last started over (it was
	// queued, or resumed after an incident). It is what MaxAttempts bounds.
	Failures int `json:"failures,omitempty"`
	// RetryAt is when a failed step is tried again; nil when no retry waits.
	RetryAt *time.Time `json:"retry_at,omitempty"`
	// LastError is why the last run failed, for the retry's prompt.
	LastError string `json:"last_error,omitempty"`
	// CutOff is set when DispatchQ cut the last run off without continuing
	// its session, so the next run is told that work may already be done.
	CutOff bool `json:"cut_off,omitempty"`
	// Incident is the open incident, nil when there is none.
	Incident *Incident `json:"incident,omitempty"`
	// Incidents counts the incidents the step has opened, open or not.
	Incidents int `json:"incidents,omitempty"`
	// Resolved is the last incident that was resumed, with the answer it was
	// resumed with, until the run it led to has started.
	Resolved *Incident `json:"resolved,omitempty"`
	// ResumeNote is the answer the step was resumed with, handed to its next
	// run and cleared once that run has started.
	ResumeNote string `json:"resume_note,omitempty"`
	// SessionID and ProviderID name the session the next attempt continues,
	// so work done in an earlier attempt is not done again. SessionModel is the
	// model it started with, when an alias named it.
	SessionID    string       `json:"session_id,omitempty"`
	ProviderID   string       `json:"provider_id,omitempty"`
	SessionModel SessionModel `json:"session_model,omitzero"`
	// WorkflowID is the workflow the step's attempts belong to, so a later
	// attempt joins it without depending on history being written yet.
	WorkflowID string `json:"workflow_id,omitempty"`
}

// InputRequest is a question a run asked through `dispatchq needs-input`. It
// is kept by task, not by run: a run that pauses on a rate limit after asking
// continues as a new run, and the question still stands when that one ends.
type InputRequest struct {
	RunID    string    `json:"run_id"`
	Question string    `json:"question"`
	At       time.Time `json:"at"`
}

// Step returns the bookkeeping of a recoverable step.
func (s *State) Step(taskID string) (StepState, bool) {
	st, ok := s.Steps[taskID]
	return st, ok
}

// SetStep stores the bookkeeping of a recoverable step.
func (s *State) SetStep(taskID string, st StepState) {
	if s.Steps == nil {
		s.Steps = map[string]StepState{}
	}
	s.Steps[taskID] = st
}

// ClearStep forgets a step's bookkeeping.
func (s *State) ClearStep(taskID string) { delete(s.Steps, taskID) }

// RequestInput records the question a run asked.
func (s *State) RequestInput(taskID string, req InputRequest) {
	if s.InputRequests == nil {
		s.InputRequests = map[string]InputRequest{}
	}
	s.InputRequests[taskID] = req
}

// InputRequested returns the question a task's run asked, if one did.
func (s *State) InputRequested(taskID string) (InputRequest, bool) {
	r, ok := s.InputRequests[taskID]
	return r, ok
}

// ClearInputRequest forgets the question once the run that asked it ended.
func (s *State) ClearInputRequest(taskID string) { delete(s.InputRequests, taskID) }

// RequestStepCancel records that the operator canceled a workflow step and
// everything waiting on it. The daemon carries it out on its next pass.
func (s *State) RequestStepCancel(taskID string, at time.Time) {
	if s.StepCancels == nil {
		s.StepCancels = map[string]time.Time{}
	}
	s.StepCancels[taskID] = at
}

// StepCancelRequested reports whether the step is being canceled.
func (s *State) StepCancelRequested(taskID string) bool {
	_, ok := s.StepCancels[taskID]
	return ok
}

// ClearStepCancel forgets a cancellation that has been carried out.
func (s *State) ClearStepCancel(taskID string) { delete(s.StepCancels, taskID) }
