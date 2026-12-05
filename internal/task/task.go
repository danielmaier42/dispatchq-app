// Package task defines the dispatchq task model and its validation rules.
package task

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/robfig/cron/v3"
)

// Trigger is how a task becomes eligible to run.
type Trigger string

const (
	// TriggerASAP runs the task once, as soon as the limit allows.
	TriggerASAP Trigger = "asap"
	// TriggerFixed runs the task once, at or after a fixed time (earliest start).
	TriggerFixed Trigger = "fixed"
	// TriggerCron runs the task repeatedly on a crontab schedule.
	TriggerCron Trigger = "cron"
)

// Kind is what a queued job actually runs.
type Kind string

const (
	// KindAgent runs the prompt through an agent harness on a provider. It is
	// the default: a task that names no kind — every task written before there
	// was a choice — is an agent job.
	KindAgent Kind = "agent"
	// KindScript runs the prompt as a script, deterministically and without any
	// model. No provider is chosen, no allowance is spent, and a rate limit
	// never holds it up.
	KindScript Kind = "script"
)

// Permissions selects how Claude Code's permission prompts are handled.
type Permissions string

const (
	// PermissionsDefault leaves Claude Code's permission prompts in place.
	PermissionsDefault Permissions = "default"
	// PermissionsSkip bypasses all permission prompts for this task.
	PermissionsSkip Permissions = "skip"
)

// ModelDefault means the task uses the global default model.
const ModelDefault = ""

// CronParser accepts standard 5-field crontab expressions.
var CronParser = cron.NewParser(
	cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow,
)

// Task is a single queued unit of work for Claude Code.
type Task struct {
	// ID is a stable unique identifier.
	ID string `toml:"id" json:"id"`
	// Name is a human-readable label.
	Name string `toml:"name" json:"name"`
	// Kind is what the job runs: an agent harness (the default, and what an
	// empty value means) or a script. It decides how Prompt is read.
	Kind Kind `toml:"kind,omitempty" json:"kind,omitempty"`
	// Prompt is the instruction sent to Claude Code — or, for a script job, the
	// script itself. One field, because it is the same thing from the queue's
	// point of view: the text that says what this job does.
	Prompt string `toml:"prompt" json:"prompt"`
	// SourceFile, when set, replaces the inline Prompt with a file: the prompt
	// (or, for a script job, the script) is read from this absolute path at the
	// start of every run, so the job always runs what the file says now. A job
	// has one or the other, never both. A file that cannot be read fails the
	// run with the reason; it is not checked when the job is filed, because a
	// job earlier in the chain may well be what writes it.
	SourceFile string `toml:"source_file,omitempty" json:"source_file,omitempty"`
	// WorkingDir is the directory Claude Code runs in (the task's context).
	WorkingDir string `toml:"working_dir" json:"working_dir"`
	// Group is the free-text folder the queue shows this task under. Empty means
	// the task is ungrouped and sits in the plain list. A group exists only as
	// long as a task names it: there is nothing else to create or delete.
	// It is always written to JSON, empty included: the API reads an absent
	// group as "leave it alone" (the task form does not show it), so a client
	// that marshals a task has to be able to say "no group" as well.
	Group string `toml:"group,omitempty" json:"group"`

	// Trigger selects how the task becomes eligible.
	Trigger Trigger `toml:"trigger" json:"trigger"`
	// FixedAt is the earliest start time for TriggerFixed.
	FixedAt time.Time `toml:"fixed_at,omitempty" json:"fixed_at,omitzero"`
	// Cron is the crontab expression for TriggerCron.
	Cron string `toml:"cron,omitempty" json:"cron,omitempty"`

	// Parallel allows this task to run alongside other parallel tasks.
	Parallel bool `toml:"parallel" json:"parallel"`
	// Enabled toggles the task without deleting it.
	Enabled bool `toml:"enabled" json:"enabled"`

	// Provider selects the configured provider instance this task runs on, by
	// its stable id (see internal/provider). Empty inherits the global default
	// provider, which is what every task migrated from a pre-provider config
	// does.
	Provider string `toml:"provider,omitempty" json:"provider,omitempty"`
	// Pool selects a provider pool instead of one provider: every run goes to
	// the member whose allowance is most at risk of expiring unused (see
	// provider.RankPool). It excludes Provider; empty means the task names a
	// provider (or the default) instead.
	Pool string `toml:"pool,omitempty" json:"pool,omitempty"`
	// Backfill makes the task spare-capacity work: it runs only on a provider
	// whose allowance is at risk of going unused, its urgency above the
	// threshold in the settings (see provider.ScoreProvider). On a pool only
	// such members take it; on a provider it waits until that one is. Until
	// then it stays due and holds, whatever its trigger, and it never goes to a
	// fallback. Among due tasks it comes after every other.
	Backfill bool `toml:"backfill,omitempty" json:"backfill,omitempty"`
	// Model overrides the effective provider's default model when non-empty.
	Model string `toml:"model,omitempty" json:"model,omitempty"`
	// ReasoningEffort asks the model to think harder or less hard. It is passed
	// only to a provider whose adapter takes such a setting, and ignored by the
	// rest, so it is safe to carry on a task that later moves to another one.
	ReasoningEffort string `toml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	// Permissions decides how Claude Code's permission prompts are handled.
	Permissions Permissions `toml:"permissions" json:"permissions"`
	// NotifyOnResult sends a notification with the outcome and last result
	// message when the run finishes (success or failure), not just on failures.
	NotifyOnResult bool `toml:"notify_on_result,omitempty" json:"notify_on_result,omitempty"`
	// DependsOn lists the one-shot job ids this task waits for. It becomes
	// eligible only once every one of them has reached a terminal result —
	// success, failure, auth error or cancellation. A rate-limited job that is
	// still scheduled to resume has not finished, so the wait continues.
	//
	// Dependencies are fixed when the task is queued and never change
	// afterwards. That is what rules out a cycle: a job can only name jobs that
	// already existed when it was created.
	DependsOn []string `toml:"depends_on,omitempty" json:"depends_on,omitempty"`
	// IncludeResults asks for what the dependencies answered to be put in front
	// of this task's prompt, so a join can consolidate them without going
	// looking for run logs. It means nothing without DependsOn.
	IncludeResults bool `toml:"include_results,omitempty" json:"include_results,omitempty"`

	// Recoverable makes a one-shot job a workflow step that is not given up on.
	// A failed run is tried again until MaxAttempts runs have failed; then, or
	// as soon as a run says it needs a person (`dispatchq needs-input`), the job
	// stays in the queue with an open incident instead of being retired. It
	// runs again, continuing its own session where it can, once the incident is
	// resumed (`dispatchq step resume`), and leaves the queue only on success or
	// when the step is canceled. A rate-limit pause or a run DispatchQ cut off
	// counts as neither a failure nor an incident.
	Recoverable bool `toml:"recoverable,omitempty" json:"recoverable,omitempty"`
	// MaxAttempts is how many failed runs a recoverable job may have before
	// its failure becomes an incident. Zero means one: no retry.
	MaxAttempts int `toml:"max_attempts,omitempty" json:"max_attempts,omitempty"`
	// AfterSuccess names a job this one waits for to succeed. Unlike
	// DependsOn, a failure does not release it: it runs once the job named
	// here has a successful run and has left the queue, and it is dropped
	// from the queue if that job leaves it any other way (canceled, deleted).
	AfterSuccess string `toml:"after_success,omitempty" json:"after_success,omitempty"`
	// OnIncident names a recoverable job this one handles incidents of: it
	// runs once for every incident that job opens (a failure after its
	// retries, a question it asked), with the incident in front of its
	// prompt, and stays queued in between. It leaves the queue with the job
	// it handles.
	OnIncident string `toml:"on_incident,omitempty" json:"on_incident,omitempty"`

	// ParentRun is the run that queued this task, when one did.
	ParentRun string `toml:"parent_run,omitempty" json:"parent_run,omitempty"`
	// WorkflowID groups everything that came out of one piece of work. A task
	// queued by a run inherits that run's workflow; a run that has none starts
	// one under its own id.
	WorkflowID string `toml:"workflow_id,omitempty" json:"workflow_id,omitempty"`
	// OriginID and OriginName name the job at the root of the chain that
	// created this one: a watcher script that adds a review job, or a digest
	// that queues its join. A job added or queued from inside a run inherits
	// the calling job's origin, or takes the calling job itself when that has
	// none. Both stay empty for a job the operator created. Unlike ParentRun
	// this survives a quiet parent whose run is never written to history, which
	// is exactly the watcher case.
	OriginID   string `toml:"origin_id,omitempty" json:"origin_id,omitempty"`
	OriginName string `toml:"origin_name,omitempty" json:"origin_name,omitempty"`

	// QuietHistory keeps the task's routine runs out of the way: a run that
	// succeeds (or pauses on the rate limit, which resolves itself) is never
	// written to history and its log is deleted, so a frequent watcher job
	// neither floods the Log view nor pushes real work out of the bounded
	// history. Runs that fail, hit an auth problem or are canceled are recorded
	// like any other.
	QuietHistory bool `toml:"quiet_history,omitempty" json:"quiet_history,omitempty"`
}

// PermissionsFor maps the CLI's "skip permission prompts" switch onto the
// stored value: on is PermissionsSkip, off is PermissionsDefault.
func PermissionsFor(skip bool) Permissions {
	if skip {
		return PermissionsSkip
	}
	return PermissionsDefault
}

// Origin returns the job at the root of t's chain: its recorded origin, or t
// itself when it was not created by another job.
func (t Task) Origin() (id, name string) {
	if t.OriginID != "" {
		return t.OriginID, t.OriginName
	}
	return t.ID, t.Name
}

// IsScript reports whether the job runs its prompt as a script instead of
// handing it to an agent harness.
func (t Task) IsScript() bool { return t.Kind == KindScript }

// ErrInvalidTask is the base error for validation failures.
var ErrInvalidTask = errors.New("invalid task")

// Validate reports whether the task is well-formed.
func (t Task) Validate() error {
	if t.ID == "" {
		return fmt.Errorf("%w: missing id", ErrInvalidTask)
	}
	if err := t.checkSource(); err != nil {
		return err
	}
	if t.WorkingDir == "" {
		return fmt.Errorf("%w: missing working_dir", ErrInvalidTask)
	}

	if err := t.checkKind(); err != nil {
		return err
	}
	if t.Provider != "" && t.Pool != "" {
		return fmt.Errorf("%w: a task runs on a provider or on a pool, not both", ErrInvalidTask)
	}

	switch t.Trigger {
	case TriggerASAP:
		// no extra fields required
	case TriggerFixed:
		if t.FixedAt.IsZero() {
			return fmt.Errorf("%w: trigger %q requires fixed_at", ErrInvalidTask, t.Trigger)
		}
	case TriggerCron:
		if err := CheckCron(t.Cron); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidTask, err)
		}
	default:
		return fmt.Errorf("%w: unknown trigger %q", ErrInvalidTask, t.Trigger)
	}

	if err := CheckGroup(t.Group); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidTask, err)
	}

	switch t.Permissions {
	case PermissionsDefault, PermissionsSkip:
	default:
		return fmt.Errorf("%w: unknown permissions %q", ErrInvalidTask, t.Permissions)
	}

	// A recurring task cannot wait for a job that finishes once: its second
	// occurrence would find the same dependencies long terminal and run
	// immediately, which is not a dependency at all.
	if len(t.DependsOn) > 0 && t.Trigger == TriggerCron {
		return fmt.Errorf("%w: a recurring task cannot depend on other jobs", ErrInvalidTask)
	}
	if err := t.checkWorkflow(); err != nil {
		return err
	}
	for _, dep := range t.DependsOn {
		if dep == t.ID {
			return fmt.Errorf("%w: task %q cannot depend on itself", ErrInvalidTask, t.ID)
		}
		if err := CheckID(dep); err != nil {
			return fmt.Errorf("%w: dependency %q: %w", ErrInvalidTask, dep, err)
		}
	}

	return nil
}

// MaxAttemptsLimit bounds MaxAttempts. A step that has failed this often is
// not going to succeed on the next try; it needs someone to look at it.
const MaxAttemptsLimit = 10

// checkWorkflow validates the outcome-dependent workflow settings: a
// recoverable step, a job that runs after its success, and one that handles
// its incidents. All three are one-shot only: a recurring job has no single
// outcome to wait for, and a recurring step would reopen what it resolved.
func (t Task) checkWorkflow() error {
	if t.MaxAttempts < 0 || t.MaxAttempts > MaxAttemptsLimit {
		return fmt.Errorf("%w: max_attempts must be between 1 and %d", ErrInvalidTask, MaxAttemptsLimit)
	}
	if t.MaxAttempts > 0 && !t.Recoverable {
		return fmt.Errorf("%w: max_attempts needs a recoverable job", ErrInvalidTask)
	}
	if t.AfterSuccess != "" && t.OnIncident != "" {
		return fmt.Errorf("%w: a job runs after another's success or handles its incidents, not both", ErrInvalidTask)
	}
	if t.OnIncident != "" && t.Recoverable {
		return fmt.Errorf("%w: an incident handler cannot be recoverable itself", ErrInvalidTask)
	}
	if (t.Recoverable || t.AfterSuccess != "" || t.OnIncident != "") && t.Trigger == TriggerCron {
		return fmt.Errorf("%w: a recurring task cannot be a workflow step", ErrInvalidTask)
	}
	for _, ref := range []struct{ flag, id string }{{"after_success", t.AfterSuccess}, {"on_incident", t.OnIncident}} {
		if ref.id == "" {
			continue
		}
		if ref.id == t.ID {
			return fmt.Errorf("%w: task %q cannot wait for itself", ErrInvalidTask, t.ID)
		}
		if err := CheckID(ref.id); err != nil {
			return fmt.Errorf("%w: %s %q: %w", ErrInvalidTask, ref.flag, ref.id, err)
		}
	}
	return nil
}

// Attempts is how many failed runs the job may have before its failure
// becomes an incident.
func (t Task) Attempts() int {
	if t.MaxAttempts < 1 {
		return 1
	}
	return t.MaxAttempts
}

// noun is what the job's text is called: a script or a prompt.
func (t Task) noun() string {
	if t.IsScript() {
		return "script"
	}
	return "prompt"
}

// checkSource validates where the job's text comes from: inline, or a file
// named by an absolute path. A relative path would resolve against whatever
// directory the daemon happens to run in, which is never what was meant.
func (t Task) checkSource() error {
	if t.SourceFile == "" {
		if t.Prompt == "" {
			return fmt.Errorf("%w: missing %s", ErrInvalidTask, t.noun())
		}
		return nil
	}
	if t.Prompt != "" {
		return fmt.Errorf("%w: a job takes its %s inline or from a source_file, not both", ErrInvalidTask, t.noun())
	}
	if !filepath.IsAbs(t.SourceFile) {
		return fmt.Errorf("%w: source_file %q must be an absolute path", ErrInvalidTask, t.SourceFile)
	}
	return nil
}

// MaxSourceFileSize is the largest prompt or script file a run reads. A
// prompt file is prose and a script file a program; anything this large is
// almost certainly the wrong file. It is a sanity bound, not the command-line
// limit: a prompt passed as an argument still has to fit the system's, exactly
// as an inline one does.
const MaxSourceFileSize = 1 << 20

// ReadSource returns the text this run executes: the inline prompt, or the
// current content of the source file. Every failure names the file and says
// what is wrong with it, because the message is what the failed run shows.
func (t Task) ReadSource() (string, error) {
	if t.SourceFile == "" {
		return t.Prompt, nil
	}
	// Only a regular file is opened: opening a named pipe would block until
	// something writes to it, and the read happens while the scheduler waits.
	info, err := os.Stat(t.SourceFile)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%s file %s does not exist", t.noun(), t.SourceFile)
		}
		return "", fmt.Errorf("read %s file: %w", t.noun(), err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s file %s is not a regular file", t.noun(), t.SourceFile)
	}
	f, err := os.Open(t.SourceFile)
	if err != nil {
		return "", fmt.Errorf("read %s file: %w", t.noun(), err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, MaxSourceFileSize+1))
	if err != nil {
		return "", fmt.Errorf("read %s file %s: %w", t.noun(), t.SourceFile, err)
	}
	if len(data) > MaxSourceFileSize {
		return "", fmt.Errorf("%s file %s is larger than %d bytes", t.noun(), t.SourceFile, MaxSourceFileSize)
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", fmt.Errorf("%s file %s is empty", t.noun(), t.SourceFile)
	}
	return string(data), nil
}

// checkKind validates the job kind and the settings that only one of the two
// kinds has. A script runs no model, so anything that picks or steers one — a
// provider, a model, a reasoning effort, a permission grant a harness would ask
// for — is refused rather than stored and quietly ignored.
func (t Task) checkKind() error {
	switch t.Kind {
	case "", KindAgent:
		return nil
	case KindScript:
	default:
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidTask, t.Kind)
	}
	for _, f := range []struct{ name, value string }{
		{"provider", t.Provider},
		{"pool", t.Pool},
		{"model", t.Model},
		{"reasoning_effort", t.ReasoningEffort},
	} {
		if f.value != "" {
			return fmt.Errorf("%w: a script job runs no model, so it cannot set %s", ErrInvalidTask, f.name)
		}
	}
	if t.Permissions == PermissionsSkip {
		return fmt.Errorf("%w: a script job runs no model, so it cannot skip permission prompts", ErrInvalidTask)
	}
	if t.Backfill {
		return fmt.Errorf("%w: a script job spends no allowance, so it cannot be backfill work", ErrInvalidTask)
	}
	return nil
}

// DependenciesEqual reports whether two tasks name the same dependencies, in
// the same order. Dependencies are fixed when a task is queued, so this is what
// an edit is checked against.
func DependenciesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// CronSchedule parses the task's cron expression. It must only be called on a
// validated TriggerCron task.
func (t Task) CronSchedule() (cron.Schedule, error) {
	return CronParser.Parse(t.Cron)
}

// Slug derives a URL-safe id fragment from a human-readable name: lower-case
// letters and digits, with runs of spaces/dashes/underscores collapsed to one
// dash, at most 24 characters. An empty result becomes "task", so it is never
// empty.
func Slug(name string) string {
	var b strings.Builder
	dash := true // suppress a leading dash
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 32)
			dash = false
		case r == ' ' || r == '-' || r == '_':
			if !dash {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	slug := strings.TrimRight(b.String(), "-")
	if len(slug) > 24 {
		slug = strings.TrimRight(slug[:24], "-")
	}
	if slug == "" {
		return "task"
	}
	return slug
}

// MaxGroupLen is the longest group name the queue accepts. A group is a label
// in a list, not a description, and an unbounded one would push every row's
// controls off the screen.
const MaxGroupLen = 60

// ErrInvalidGroup is returned for a group name that cannot be stored.
var ErrInvalidGroup = errors.New("invalid group")

// CheckGroup reports whether name is usable as a group name. Empty (ungrouped)
// is always fine; anything else must be a single line of printable text, short
// enough to render as a header.
func CheckGroup(name string) error {
	if name == "" {
		return nil
	}
	if name != strings.TrimSpace(name) {
		return fmt.Errorf("%w: %q has leading or trailing whitespace", ErrInvalidGroup, name)
	}
	if utf8.RuneCountInString(name) > MaxGroupLen {
		return fmt.Errorf("%w: at most %d characters", ErrInvalidGroup, MaxGroupLen)
	}
	for _, r := range name {
		if r == '\n' || r == '\r' || r == '\t' || unicode.IsControl(r) {
			return fmt.Errorf("%w: %q contains a control character", ErrInvalidGroup, name)
		}
	}
	return nil
}

// CheckID reports whether id is usable as a task id: letters, digits, dot,
// dash and underscore only, starting with a letter or digit. Ids appear in
// API paths and file names, so a slash, space or "..", would break the app's
// own URLs. Generated ids (Slug plus a suffix) always pass; the check is for
// ids that a user or a shared file supplies.
func CheckID(id string) error {
	if id == "" {
		return fmt.Errorf("%w: missing id", ErrInvalidTask)
	}
	for i, r := range id {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			i > 0 && (r == '.' || r == '-' || r == '_')
		if !ok {
			return fmt.Errorf("%w: id %q may only contain letters, digits, '.', '-' and '_' (and must start with a letter or digit)", ErrInvalidTask, id)
		}
	}
	return nil
}
