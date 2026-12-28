package store

import (
	"cmp"
	"time"

	"github.com/danielmaier42/claudeq/internal/task"
)

// RunStatus is the outcome (or current state) of a run.
type RunStatus string

const (
	// StatusRunning means the run is currently executing.
	StatusRunning RunStatus = "running"
	// StatusSuccess means Claude Code finished successfully.
	StatusSuccess RunStatus = "success"
	// StatusFailed means the run failed (non-auth, non-rate-limit).
	StatusFailed RunStatus = "failed"
	// StatusRateLimited means the run stopped on a rate limit and is waiting
	// for the gate to reopen (PLAN.md D1).
	StatusRateLimited RunStatus = "rate_limited_waiting"
	// StatusAuthError means Claude Code reported a login/authentication problem.
	StatusAuthError RunStatus = "auth_error"
	// StatusCanceled means the user stopped the run from the dashboard.
	StatusCanceled RunStatus = "canceled"
)

// Terminal reports whether the status is a final outcome.
func (s RunStatus) Terminal() bool {
	switch s {
	case StatusSuccess, StatusFailed, StatusAuthError, StatusCanceled:
		return true
	default:
		return false
	}
}

// RunProvider is the execution identity of one run, recorded as it was at the
// time. A run that says it used Codex with a given model keeps saying so after
// the provider is renamed, re-pointed or deleted.
type RunProvider struct {
	// ID is the provider instance the run executed on.
	ID string `json:"id,omitempty"`
	// Kind is the adapter that ran it.
	Kind string `json:"kind,omitempty"`
	// Name is what that instance was called, for display without a lookup that
	// may no longer resolve.
	Name string `json:"name,omitempty"`
	// Model is the effective model; empty means the harness's own default.
	Model string `json:"model,omitempty"`
	// ReportedModel is the model the harness said it ran, where it says so: the
	// full id behind an alias, or the default behind an empty Model.
	ReportedModel string `json:"reported_model,omitempty"`
	// ResolvedModel is the full id dispatchq gave the harness for the alias in
	// Model. Empty when it passed Model on as it is.
	ResolvedModel string `json:"resolved_model,omitempty"`
	// ReasoningEffort is what the run asked for, where the harness takes one.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// AccessMode is the authority the run was given.
	AccessMode string `json:"access_mode,omitempty"`
	// Pool names the pool the run was placed through, when its task named one.
	Pool string `json:"pool,omitempty"`
}

// ScriptRunKind is what RunProvider.Kind says for the run of a script job: it
// ran no harness on no account, so there is no provider identity to record —
// only the fact that it was a script.
const ScriptRunKind = "script"

// ModelName is the model the run used as best known: what the harness
// reported, else the id dispatchq resolved an alias to, else what the task
// asked for. Empty means none is known.
func (p RunProvider) ModelName() string {
	return cmp.Or(p.ReportedModel, p.ResolvedModel, p.Model)
}

// SessionModel is what a continuation of the run's session has to know about
// its model.
func (p RunProvider) SessionModel() SessionModel {
	if p.ResolvedModel == "" {
		return SessionModel{}
	}
	return SessionModel{Alias: p.Model, ID: p.ResolvedModel}
}

// SessionModel is the model a session started with, when its task named it by
// an alias dispatchq resolved. The alias may stand for a newer model by the time
// the session continues; the session stays on the one it has.
type SessionModel struct {
	Alias string `json:"alias"`
	ID    string `json:"id"`
}

// For returns the id a continuation runs on when its task asks for model, or ""
// when nothing binds it: the session had no alias, or the task was given
// another model since.
func (m SessionModel) For(model string) string {
	if m.Alias != model {
		return ""
	}
	return m.ID
}

// IsScript reports whether the run executed a script rather than an agent
// harness. Such a run belongs to no provider and spends no allowance, so it is
// left out of anything that splits work per account.
func (p RunProvider) IsScript() bool { return p.Kind == ScriptRunKind }

// MaxFinalOutput bounds the answer kept on a run record. History is read whole
// on every load, so an answer that runs to megabytes would be paid for by every
// list of runs; past this the text is cut and said to be cut.
const MaxFinalOutput = 16 << 10

// Run is one execution of a task. History is an append-only event log; the
// latest event for a run id is authoritative (see Store.Runs).
type Run struct {
	RunID      string     `json:"run_id"`
	TaskID     string     `json:"task_id"`
	TaskName   string     `json:"task_name"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Status     RunStatus  `json:"status"`
	SessionID  string     `json:"session_id,omitempty"`
	ExitCode   int        `json:"exit_code"`
	LogPath    string     `json:"log_path"`
	Error      string     `json:"error,omitempty"`
	// PID is the process the run executes in while it is in flight; zero once
	// the run has ended or when it was never known.
	PID int `json:"pid,omitempty"`

	// Quiet marks the routine success of a quiet-history task. It is kept only
	// briefly (see QuietRunMaxAge and QuietRunsPerTask), never counts as unread,
	// is left out of the Log, `dispatchq status` and the usage statistics
	// unless they are asked to show hidden runs, and does not count against the
	// run history limit. Every other outcome of such a task is recorded without
	// it, like any other run's.
	Quiet bool `json:"quiet,omitempty"`

	// Task is a snapshot of the definition this run used, so the run can be
	// replayed from history even after the task leaves the queue.
	Task *task.Task `json:"task,omitempty"`

	// Provider is the execution identity this run actually had. It is a
	// snapshot, not a reference: editing or removing a provider afterwards must
	// not rewrite what an old run says it ran on.
	Provider RunProvider `json:"provider,omitzero"`

	// FinalOutput is the harness's own final answer, as opposed to the run log:
	// the text a dependent job consolidates and the notification quotes. Tool
	// events, diagnostics and the raw stream stay in the log and are never
	// treated as the answer.
	FinalOutput string `json:"final_output,omitempty"`
	// FinalOutputTruncated records that the answer was longer than dispatchq
	// keeps. History is read into memory on every load, so one run cannot be
	// allowed to grow it without bound — and a reader has to be told that what
	// they see is not all of it.
	FinalOutputTruncated bool `json:"final_output_truncated,omitempty"`

	// WorkflowID groups the runs of one piece of work: a job queued by another
	// job inherits its parent's workflow, and a run that has none starts one
	// under its own id. That is what turns a fan-out and its join — or an
	// ordinary self-queued chain — into something the app can show together.
	WorkflowID string `json:"workflow_id,omitempty"`
	// ParentRunID is the run that queued this run's task, when one did.
	ParentRunID string `json:"parent_run_id,omitempty"`

	// ResumeAt is when a rate-limited run is scheduled to resume its session,
	// so the pause is visible as a plan rather than a dead end. Set only for
	// StatusRateLimited.
	ResumeAt *time.Time `json:"resume_at,omitempty"`

	// NeedsInput is the question the run asked through `dispatchq
	// needs-input`. Such a run is recorded as failed: it did not do its job.
	NeedsInput string `json:"needs_input,omitempty"`
	// RetryAt is when a recoverable step whose run failed is tried again.
	RetryAt *time.Time `json:"retry_at,omitempty"`
	// Incident is the number of the incident the run opened on its
	// recoverable step, zero when it opened none.
	Incident int `json:"incident,omitempty"`
	// Attempt is which run of a recoverable step this was, from 1.
	Attempt int `json:"attempt,omitempty"`

	// Metrics reported by the CLI's result event (zero when unavailable).
	CostUSD      float64 `json:"cost_usd,omitempty"`
	InputTokens  int     `json:"input_tokens,omitempty"`
	OutputTokens int     `json:"output_tokens,omitempty"`
	NumTurns     int     `json:"num_turns,omitempty"`
	DurationMS   int64   `json:"duration_ms,omitempty"`
}
