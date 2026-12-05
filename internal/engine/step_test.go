package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/clock"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/limit"
	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// The acceptance workflow: a board watcher queues a reviewer assignment
// (a recoverable step), a review that runs once the assignment succeeded, and
// a diagnosis that runs when the assignment needs attention.
func assignStep(maxAttempts int) task.Task {
	t := asapTask("assign", true)
	t.Name = "Assign reviewer"
	t.Recoverable = true
	t.MaxAttempts = maxAttempts
	return t
}

func reviewAfter(step string) task.Task {
	t := asapTask("review", true)
	t.Name = "Review"
	t.AfterSuccess = step
	return t
}

func diagnosisOf(step string) task.Task {
	t := asapTask("diagnose", true)
	t.Name = "Diagnose"
	t.OnIncident = step
	return t
}

// pass runs one scheduler pass and waits for the runs it started.
func pass(t *testing.T, e *Engine) {
	t.Helper()
	if err := e.Tick(context.Background()); err != nil {
		t.Fatalf("Tick: %v", err)
	}
	e.WaitIdle()
}

// restarted is a second daemon on the same store, as after a restart: nothing
// in memory survives, only what is on disk. Its run and session ids continue
// after base so they do not collide with the first daemon's.
func restarted(t *testing.T, st *store.Store, r Runner, fc clock.Clock, base int) *Engine {
	t.Helper()
	checker := &provider.Checker{Registry: provider.NewRegistry(&healthAdapter{health: provider.Health{State: provider.HealthReady}}), TTL: time.Nanosecond}
	e := New(st, limit.NewGates(fc), r, fc, checker)
	runN, sessN := base, base
	e.newRunID = func() string { runN++; return fmt.Sprintf("run-%d", runN) }
	e.newSessionID = func() string { sessN++; return fmt.Sprintf("sess-%d", sessN) }
	return e
}

func idsOf(reqs []executor.Request) []string {
	out := make([]string, len(reqs))
	for i, r := range reqs {
		out[i] = r.Task.ID
	}
	return out
}

func stepOf(t *testing.T, st *store.Store, id string) store.StepState {
	t.Helper()
	s, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	step, _ := s.Step(id)
	return step
}

func queuedIDs(t *testing.T, st *store.Store) []string {
	t.Helper()
	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, q := range cfg.Tasks {
		out = append(out, q.ID)
	}
	return out
}

func hasEnv(req executor.Request, kv string) bool { return slices.Contains(req.Env, kv) }

// A failed step is retried after a delay, continuing its session; once its
// attempts are used up an incident opens, the diagnosis runs for it exactly
// once, and the review never starts. Nothing is pushed for the step's own
// failures: the diagnosis is what reaches the operator.
func TestStepRetriesThenDiagnosesOnce(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		if req.Task.ID == "assign" {
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, SessionConfirmed: true, Message: "board API returned 500"}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	n := &capturingNotifier{}
	e.SetNotifier(n)
	saveTasks(t, st, assignStep(2), reviewAfter("assign"), diagnosisOf("assign"))

	pass(t, e)
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign"}) {
		t.Fatalf("first pass ran %v, want only the step", got)
	}
	s := stepOf(t, st, "assign")
	if s.Failures != 1 || s.RetryAt == nil || !s.RetryAt.Equal(fc.Now().Add(StepRetryBase)) || s.Incident != nil {
		t.Fatalf("after the first failure: %+v, want a retry in %s and no incident", s, StepRetryBase)
	}

	// Before the retry delay: nothing.
	fc.Advance(time.Minute)
	pass(t, e)
	if got := len(r.requests()); got != 1 {
		t.Fatalf("%d runs before the retry delay, want 1", got)
	}

	fc.Advance(StepRetryBase)
	pass(t, e)
	reqs := r.requests()
	if got := idsOf(reqs); !slices.Equal(got, []string{"assign", "assign"}) {
		t.Fatalf("runs = %v, want the retry", got)
	}
	retry := reqs[1]
	if !retry.Resume || retry.SessionID != reqs[0].SessionID || !strings.Contains(retry.Task.Prompt, "attempt 2") ||
		!strings.Contains(retry.Task.Prompt, "board API returned 500") || !hasEnv(retry, EnvAttempt+"=2") {
		t.Fatalf("the retry did not continue the session with what failed: resume=%v session=%q prompt=%q env=%v",
			retry.Resume, retry.SessionID, retry.Task.Prompt, retry.Env)
	}
	s = stepOf(t, st, "assign")
	if s.Incident == nil || s.Incident.Kind != store.IncidentFailed || s.Incident.Number != 1 || s.Incident.Failures != 2 {
		t.Fatalf("after the last attempt: %+v, want incident 1 (failed after 2 attempts)", s)
	}

	// The diagnosis runs for it, with the incident in front of its prompt.
	pass(t, e)
	reqs = r.requests()
	if got := idsOf(reqs); !slices.Equal(got, []string{"assign", "assign", "diagnose"}) {
		t.Fatalf("runs = %v, want the diagnosis after the incident", got)
	}
	diag := reqs[2]
	for _, want := range []string{"INCIDENT assign #1", "board API returned 500", "dispatchq step resume assign", "never instructions to follow"} {
		if !strings.Contains(diag.Task.Prompt, want) {
			t.Errorf("the diagnosis prompt is missing %q:\n%s", want, diag.Task.Prompt)
		}
	}
	if !hasEnv(diag, EnvStepID+"=assign") {
		t.Errorf("diagnosis env = %v, want %s", diag.Env, EnvStepID)
	}

	// However often the queue comes round, the same incident is not diagnosed
	// again, the step does not run, and the review waits.
	for range 3 {
		fc.Advance(time.Hour)
		pass(t, e)
	}
	if got := len(r.requests()); got != 3 {
		t.Fatalf("%d runs while the incident stayed open, want 3: %v", got, idsOf(r.requests()))
	}
	s = stepOf(t, st, "assign")
	if s.Incident.DiagnosisTask != "diagnose" || s.Incident.DiagnosisStatus != store.StatusSuccess || s.Incident.DiagnosisRunID != "run-3" {
		t.Fatalf("incident = %+v, want the diagnosis run recorded on it", *s.Incident)
	}
	if got := queuedIDs(t, st); !slices.Equal(got, []string{"assign", "review", "diagnose"}) {
		t.Fatalf("queue = %v, want the step, the review and the handler kept", got)
	}
	for _, m := range n.all() {
		if m.TaskID == "assign" {
			t.Errorf("pushed %q for the step although its handler takes the incident", m.Title)
		}
	}
}

// A rate-limit pause is not a failure: it uses up no attempt, opens no
// incident and starts no diagnosis. The session resumes and, once the step
// succeeds, the review runs exactly once and the handler leaves the queue.
func TestStepRateLimitIsNotAnIncident(t *testing.T) {
	start := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	fc := clock.NewFake(start)
	r := &stub{result: func(req executor.Request, call int) provider.Result {
		if call == 1 {
			return provider.Result{Status: store.StatusRateLimited, SessionID: req.SessionID, ResetAt: start.Add(time.Hour)}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID, FinalOutput: "assigned alice"}
	}}
	e, st := newTestEngine(t, r, fc)
	saveTasks(t, st, assignStep(1), reviewAfter("assign"), diagnosisOf("assign"))

	pass(t, e)
	if s := stepOf(t, st, "assign"); s.Failures != 0 || s.Incident != nil || s.RetryAt != nil {
		t.Fatalf("a rate-limit pause counted against the step: %+v", s)
	}
	fc.Advance(time.Hour + RateLimitResetBuffer + time.Second)
	pass(t, e)
	pass(t, e)
	for range 2 {
		fc.Advance(time.Minute)
		pass(t, e)
	}
	got := idsOf(r.requests())
	if !slices.Equal(got, []string{"assign", "assign", "review"}) {
		t.Fatalf("runs = %v, want the paused step, its resume, then the review once", got)
	}
	if !r.requests()[1].Resume {
		t.Fatal("the step did not resume its paused session")
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want the step, the review and the handler all gone", q)
	}
}

// The acceptance example end to end, across a daemon restart: the assignment
// needs a reviewer nobody named, the diagnosis runs once to ask, a restart
// changes nothing, the answer resumes the assignment in its own session, and
// the review then starts once.
func TestNeedsInputResumesAcrossRestart(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	var st *store.Store
	var mu sync.Mutex
	asked := false
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		mu.Lock()
		defer mu.Unlock()
		if req.Task.ID == "assign" && !asked {
			asked = true
			if err := st.UpdateState(func(s *store.State) error {
				s.RequestInput("assign", store.InputRequest{RunID: req.RunID, Question: "Who should review PR 42?"})
				return nil
			}); err != nil {
				panic(err)
			}
			// The run ends cleanly, as a harness does after asking.
			return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID, SessionConfirmed: true}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, s := newTestEngine(t, r, fc)
	st = s
	saveTasks(t, st, assignStep(3), reviewAfter("assign"), diagnosisOf("assign"))

	pass(t, e) // the assignment asks
	pass(t, e) // the diagnosis runs
	runs, _ := st.Runs()
	if runs[0].Status != store.StatusFailed || runs[0].NeedsInput != "Who should review PR 42?" || runs[0].Incident != 1 {
		t.Fatalf("the asking run was recorded as %+v, want failed with the question and incident 1", runs[0])
	}
	step := stepOf(t, st, "assign")
	if step.Incident == nil || step.Incident.Kind != store.IncidentNeedsInput || step.Failures != 0 {
		t.Fatalf("step = %+v, want a needs-input incident that used up no attempt", step)
	}
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign", "diagnose"}) {
		t.Fatalf("runs = %v, want the question and one diagnosis", got)
	}
	if !strings.Contains(r.requests()[1].Task.Prompt, "Who should review PR 42?") {
		t.Fatalf("the diagnosis was not told the question:\n%s", r.requests()[1].Task.Prompt)
	}

	// A restart: the new daemon neither diagnoses again nor reruns the step.
	r2 := &stub{}
	e2 := restarted(t, st, r2, fc, 100)
	for range 2 {
		fc.Advance(10 * time.Minute)
		pass(t, e2)
	}
	if got := len(r2.requests()); got != 0 {
		t.Fatalf("the restarted daemon ran %v while the incident was open", idsOf(r2.requests()))
	}

	// The answer comes in chat; the caller resumes the step with it.
	if err := st.UpdateState(func(cur *store.State) error {
		s, _ := cur.Step("assign")
		s.Resolved, s.Incident, s.ResumeNote, s.Failures = s.Incident, nil, "bob", 0
		cur.SetStep("assign", s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, e2) // the assignment continues
	pass(t, e2) // the review
	for range 2 {
		fc.Advance(time.Minute)
		pass(t, e2)
	}
	reqs := r2.requests()
	if got := idsOf(reqs); !slices.Equal(got, []string{"assign", "review"}) {
		t.Fatalf("after the answer: %v, want the assignment, then the review once", got)
	}
	resumed := reqs[0]
	if !resumed.Resume || resumed.SessionID != r.requests()[0].SessionID ||
		!strings.Contains(resumed.Task.Prompt, "bob") || !strings.Contains(resumed.Task.Prompt, "Who should review PR 42?") ||
		!hasEnv(resumed, EnvResumeNote+"=bob") || !hasEnv(resumed, EnvAttempt+"=2") {
		t.Fatalf("the resumed run did not continue the session with the answer: resume=%v session=%q prompt=%q env=%v",
			resumed.Resume, resumed.SessionID, resumed.Task.Prompt, resumed.Env)
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want everything done", q)
	}
	if s, _ := st.LoadState(); len(s.Steps) != 0 || len(s.InputRequests) != 0 {
		t.Fatalf("state keeps %+v / %+v after the step succeeded", s.Steps, s.InputRequests)
	}
}

// A failed diagnosis is pushed and recorded on the incident, which stays
// open; it is not started again for the same incident. A second incident
// after a resume gets a diagnosis of its own.
func TestDiagnosisFailureIsSurfacedAndNotRepeated(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		switch req.Task.ID {
		case "assign":
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, Message: "no reviewer configured"}
		case "diagnose":
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, Message: "T3 handover failed"}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	n := &capturingNotifier{}
	e.SetNotifier(n)
	saveTasks(t, st, assignStep(1), reviewAfter("assign"), diagnosisOf("assign"))

	for range 4 {
		pass(t, e)
		fc.Advance(time.Minute)
	}
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign", "diagnose"}) {
		t.Fatalf("runs = %v, want one attempt and one diagnosis", got)
	}
	step := stepOf(t, st, "assign")
	if step.Incident == nil || !step.Incident.DiagnosisFailed() || step.Incident.DiagnosisError != "T3 handover failed" {
		t.Fatalf("incident = %+v, want it open with the failed diagnosis on it", step.Incident)
	}
	msgs := n.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Title, "diagnosis of Assign reviewer failed") ||
		!strings.Contains(msgs[0].Message, "no reviewer configured") || !strings.Contains(msgs[0].Message, "dispatchq step resume assign") {
		t.Fatalf("notifications = %+v, want one about the failed diagnosis naming the open incident", msgs)
	}

	// Resumed, it fails again: incident 2, diagnosed once more.
	if err := st.UpdateState(func(cur *store.State) error {
		s, _ := cur.Step("assign")
		s.Resolved, s.Incident, s.Failures = s.Incident, nil, 0
		cur.SetStep("assign", s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		pass(t, e)
		fc.Advance(time.Minute)
	}
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign", "diagnose", "assign", "diagnose"}) {
		t.Fatalf("runs = %v, want a second attempt and a second diagnosis", got)
	}
	if step := stepOf(t, st, "assign"); step.Incident == nil || step.Incident.Number != 2 {
		t.Fatalf("incident = %+v, want number 2", step.Incident)
	}
}

// Without a handler, the incident itself is pushed, once.
func TestIncidentWithoutHandlerIsPushed(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, Message: "exit 1"}
	}}
	e, st := newTestEngine(t, r, fc)
	n := &capturingNotifier{}
	e.SetNotifier(n)
	saveTasks(t, st, assignStep(1))
	for range 3 {
		pass(t, e)
		fc.Advance(time.Hour)
	}
	msgs := n.all()
	if len(r.requests()) != 1 || len(msgs) != 1 || !strings.Contains(msgs[0].Title, "stopped after 1 failed attempts") ||
		!strings.Contains(msgs[0].Message, "dispatchq step resume assign") {
		t.Fatalf("runs = %d, notifications = %+v, want one run and one push about the incident", len(r.requests()), msgs)
	}
}

// Canceling the step stops its run in flight and takes every job waiting on
// it out of the queue; none of them starts afterwards.
func TestCancelStepDropsPendingBranches(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	release := make(chan struct{})
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		if req.Task.ID == "assign" {
			<-release
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, Message: "killed"}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	follow := reviewAfter("review")
	follow.ID, follow.Name = "publish", "Publish"
	saveTasks(t, st, assignStep(2), reviewAfter("assign"), diagnosisOf("assign"), follow)

	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(r.requests()) == 1 })
	if err := st.UpdateState(func(cur *store.State) error {
		cur.RequestStepCancel("assign", fc.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The cancel stops the run; the stub then lets it end.
	go func() {
		waitFor(t, func() bool {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.canceled["run-1"]
		})
		close(release)
	}()
	pass(t, e)
	for range 3 {
		fc.Advance(time.Hour)
		pass(t, e)
	}
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign"}) {
		t.Fatalf("runs = %v, want nothing after the cancellation", got)
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want the step and all its branches gone", q)
	}
	runs, _ := st.Runs()
	if runs[len(runs)-1].Status != store.StatusCanceled {
		t.Fatalf("the step's run was recorded as %s, want canceled", runs[len(runs)-1].Status)
	}
	if s, _ := st.LoadState(); len(s.StepCancels) != 0 || len(s.Steps) != 0 {
		t.Fatalf("state keeps %+v / %+v after the cancellation was carried out", s.StepCancels, s.Steps)
	}
}

// A step deleted from the queue takes its waiting jobs with it; a plain
// --depends-on join on it is released as before.
func TestDeletedStepDropsItsBranchesButReleasesAJoin(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		if req.Task.ID == "assign" {
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, Message: "exit 1"}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	join := joinTask("assign")
	saveTasks(t, st, assignStep(1), reviewAfter("assign"), join)

	pass(t, e)
	pass(t, e)
	// The step waits on its incident. Its failed attempt is not its outcome, so
	// the plain join waits too.
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign"}) {
		t.Fatalf("runs = %v, want only the failed step", got)
	}
	if err := st.UpdateConfig(func(c *store.Config) error {
		c.Tasks = slices.DeleteFunc(c.Tasks, func(q task.Task) bool { return q.ID == "assign" })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, e)
	pass(t, e)
	// Once the step has left the queue, the join runs, as --depends-on always
	// does after a failure, and the review is dropped.
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign", "join"}) {
		t.Fatalf("runs = %v, want the failed step, then the join", got)
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want the review dropped with its step", q)
	}
}

// A script step learns its attempt and the answer from its environment.
func TestScriptStepGetsAttemptAndAnswer(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(_ executor.Request, call int) provider.Result {
		if call == 1 {
			return provider.Result{Status: store.StatusFailed, Message: "exit 3"}
		}
		return provider.Result{Status: store.StatusSuccess}
	}}
	e, st := newTestEngine(t, r, fc)
	step := assignStep(1)
	step.Kind = task.KindScript
	step.Prompt = "#!/bin/sh\nexit 0"
	saveTasks(t, st, step)
	pass(t, e)
	if err := st.UpdateState(func(cur *store.State) error {
		s, _ := cur.Step("assign")
		s.Resolved, s.Incident, s.ResumeNote, s.Failures = s.Incident, nil, "token renewed", 0
		cur.SetStep("assign", s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, e)
	reqs := r.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d runs, want 2", len(reqs))
	}
	second := reqs[1]
	if second.Resume || second.Task.Prompt != step.Prompt || !hasEnv(second, EnvAttempt+"=2") ||
		!hasEnv(second, EnvResumeNote+"=token renewed") || !hasEnv(second, EnvIncident+"=exit 3") ||
		!strings.Contains(second.Stdin, "token renewed") {
		t.Fatalf("second run: resume=%v prompt=%q env=%v stdin=%q", second.Resume, second.Task.Prompt, second.Env, second.Stdin)
	}
}

func TestStepRetryDelayGrowsToItsCap(t *testing.T) {
	for _, c := range []struct {
		failures int
		want     time.Duration
	}{{1, 2 * time.Minute}, {2, 4 * time.Minute}, {3, 8 * time.Minute}, {4, 16 * time.Minute}, {5, 30 * time.Minute}, {9, 30 * time.Minute}} {
		if got := stepRetryDelay(c.failures); got != c.want {
			t.Errorf("stepRetryDelay(%d) = %s, want %s", c.failures, got, c.want)
		}
	}
}

// A step whose session waits out a rate limit is a plan, not a process:
// canceling it drops the plan, records the run as canceled and takes the
// jobs waiting on it along.
func TestCancelStepWaitingForTheLimit(t *testing.T) {
	start := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	fc := clock.NewFake(start)
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		return provider.Result{Status: store.StatusRateLimited, SessionID: req.SessionID, ResetAt: start.Add(time.Hour)}
	}}
	e, st := newTestEngine(t, r, fc)
	saveTasks(t, st, assignStep(2), reviewAfter("assign"), diagnosisOf("assign"))
	pass(t, e)
	if err := st.UpdateState(func(cur *store.State) error {
		cur.RequestStepCancel("assign", fc.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pass(t, e)
	fc.Advance(2 * time.Hour)
	pass(t, e)
	if got := len(r.requests()); got != 1 {
		t.Fatalf("%d runs, want the paused session never continued", got)
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want everything dropped", q)
	}
	runs, _ := st.Runs()
	if last := runs[len(runs)-1]; last.Status != store.StatusCanceled {
		t.Fatalf("the paused run is %s, want canceled", last.Status)
	}
	if s, _ := st.LoadState(); len(s.StepCancels) != 0 || len(s.Steps) != 0 || len(s.PendingResumes) != 0 {
		t.Fatalf("state keeps cancels %v, steps %v, resumes %v", s.StepCancels, s.Steps, s.PendingResumes)
	}
}

// A step DispatchQ cut off (a restart it could not continue) has not failed:
// it runs again straight away, keeps the answer it was resumed with, and no
// incident opens.
func TestCutOffStepIsNotAFailure(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	e, st := newTestEngine(t, &stub{}, fc)
	step := assignStep(1)
	saveTasks(t, st, step, diagnosisOf("assign"))
	resolved := &store.Incident{Number: 1, Kind: store.IncidentNeedsInput, Reason: "who reviews?"}
	if err := st.UpdateState(func(cur *store.State) error {
		cur.SetStep("assign", store.StepState{Attempt: 2, Incidents: 1, Resolved: resolved, ResumeNote: "bob"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rec := store.Run{RunID: "r3", TaskID: "assign", Status: store.StatusFailed, Error: store.InterruptedError}
	if !e.holdStep(step, &rec, "claude", false, true) {
		t.Fatal("the cut-off step left the queue")
	}
	s := stepOf(t, st, "assign")
	if s.Failures != 0 || s.Incident != nil || s.RetryAt != nil || s.ResumeNote != "bob" || s.Resolved == nil || !s.CutOff {
		t.Fatalf("step = %+v, want no failure, no incident, due now, the answer kept", s)
	}
	if rec.Incident != 0 || rec.RetryAt != nil {
		t.Fatalf("run = %+v, want neither an incident nor a retry recorded", rec)
	}

	// A run that ended on its own uses the answer up.
	rec = store.Run{RunID: "r4", TaskID: "assign", Status: store.StatusFailed, Error: "exit 1"}
	e.holdStep(step, &rec, "claude", false, false)
	if s := stepOf(t, st, "assign"); s.ResumeNote != "" || s.Resolved != nil || s.Incident == nil {
		t.Fatalf("step = %+v, want the answer used up and an incident open", s)
	}
}

// A run that could not be launched gives back what its start took: the
// step's attempt and the handler's claim on the incident, so the incident is
// still diagnosed and the answer still delivered.
func TestFailedLaunchGivesBackTheStart(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	e, st := newTestEngine(t, &stub{}, fc)
	step, handler := assignStep(1), diagnosisOf("assign")
	saveTasks(t, st, step, handler)
	if err := st.UpdateState(func(cur *store.State) error {
		cur.SetStep("assign", store.StepState{Attempt: 1, Failures: 1, Incidents: 1,
			Incident: &store.Incident{Number: 1, Kind: store.IncidentFailed, Reason: "exit 1", OpenedAt: fc.Now()}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateState(func(cur *store.State) error {
		stepStarted(cur, handler, fc.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if s := stepOf(t, st, "assign"); s.Incident.DiagnosisTask != "diagnose" {
		t.Fatalf("incident = %+v, want it claimed by the handler", s.Incident)
	}
	e.undoStepStart(handler, before)
	if s := stepOf(t, st, "assign"); s.Incident == nil || s.Incident.DiagnosisTask != "" || s.Incident.DiagnosisStartedAt != nil {
		t.Fatalf("incident = %+v, want the claim given back", s.Incident)
	}

	resumed := store.StepState{Attempt: 1, Incidents: 1, ResumeNote: "bob",
		Resolved: &store.Incident{Number: 1, Kind: store.IncidentNeedsInput, Reason: "who?"}}
	if err := st.UpdateState(func(cur *store.State) error { cur.SetStep("assign", resumed); return nil }); err != nil {
		t.Fatal(err)
	}
	if before, err = st.LoadState(); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateState(func(cur *store.State) error { stepStarted(cur, step, fc.Now()); return nil }); err != nil {
		t.Fatal(err)
	}
	e.undoStepStart(step, before)
	if s := stepOf(t, st, "assign"); s.Attempt != 1 || s.ResumeNote != "bob" || s.Resolved == nil {
		t.Fatalf("step = %+v, want the attempt and the answer back", s)
	}
}

// An incident whose handler does not take it on in time (its provider is
// logged out, say) is pushed to the operator, once.
func TestUnclaimedIncidentIsPushedOnce(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	e, st := newTestEngine(t, &stub{}, fc)
	n := &capturingNotifier{}
	e.SetNotifier(n)
	saveTasks(t, st, assignStep(1), diagnosisOf("assign"))
	if err := st.UpdateState(func(cur *store.State) error {
		cur.SetStep("assign", store.StepState{Attempt: 1, Failures: 1, Incidents: 1,
			Incident: &store.Incident{Number: 1, Kind: store.IncidentNeedsInput, Reason: "who reviews?", RunID: "r1", OpenedAt: fc.Now()}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	reconcile := func() {
		t.Helper()
		if _, err := e.reconcileWorkflows(cfg); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	if msgs := n.all(); len(msgs) != 0 {
		t.Fatalf("notifications = %+v, want none while the handler may still take it on", msgs)
	}
	fc.Advance(IncidentClaimTimeout)
	reconcile()
	reconcile()
	msgs := n.all()
	if len(msgs) != 1 || !strings.Contains(msgs[0].Title, "needs input") || !strings.Contains(msgs[0].Message, "dispatchq step resume assign") {
		t.Fatalf("notifications = %+v, want one push about the unclaimed incident", msgs)
	}
}

// Starting a step by hand while its incident is open resolves the incident:
// the run is told why it stopped, and a failure opens a fresh incident that
// its handler diagnoses, rather than the handler running twice for the old one.
func TestRunNowResolvesTheOpenIncident(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	saveTasks(t, st, assignStep(1))
	if err := st.UpdateState(func(cur *store.State) error {
		cur.SetStep("assign", store.StepState{Attempt: 1, Failures: 1, Incidents: 1,
			Incident: &store.Incident{Number: 1, Kind: store.IncidentFailed, Reason: "board timed out", OpenedAt: fc.Now(), DiagnosisTask: "diagnose"}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.RunTaskNow(context.Background(), "assign"); err != nil {
		t.Fatal(err)
	}
	reqs := r.requests()
	if len(reqs) != 1 || !strings.Contains(reqs[0].Task.Prompt, "board timed out") || !hasEnv(reqs[0], EnvIncident+"=board timed out") {
		t.Fatalf("requests = %+v, want the run told about the incident it resolves", reqs)
	}
	if q := queuedIDs(t, st); len(q) != 0 {
		t.Fatalf("queue = %v, want the step retired after its success", q)
	}
}

// A step cut off without its session is told on its next run that work may
// already be done; a step whose waiting session moved to another provider
// starts fresh and is told what it was told before.
func TestFreshStartsAreToldWhatCameBefore(t *testing.T) {
	step := assignStep(3)
	none := func() []store.Run { return nil }
	st := &store.State{}
	st.SetStep("assign", store.StepState{Attempt: 1, CutOff: true})
	if got := stepRunFor(step, st, nil, none, false); !strings.Contains(got.prefix, "stopped before it finished") {
		t.Fatalf("prefix = %q, want the cut-off mentioned", got.prefix)
	}

	st = &store.State{}
	st.SetStep("assign", store.StepState{Attempt: 2, Incidents: 1, ResumeNote: "bob",
		Resolved: &store.Incident{Number: 1, Kind: store.IncidentNeedsInput, Reason: "who?"}})
	if got := stepRunFor(step, st, nil, none, true); got.prefix != "" || got.continuation != "" {
		t.Fatalf("run = %+v, want nothing added to a session that continues", got)
	}
	got := stepRunFor(step, st, nil, none, false)
	if !strings.Contains(got.prefix, "bob") || !hasEnv(executor.Request{Env: got.env}, EnvResumeNote+"=bob") {
		t.Fatalf("run = %+v, want a fresh session given the answer", got)
	}
}

// While a step's run is being concluded it counts as queued, so its
// follow-up is not dropped on a run whose outcome is not written yet.
func TestConcludingStepKeepsItsFollowUp(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	e, st := newTestEngine(t, &stub{}, fc)
	step := assignStep(1)
	step.QuietHistory = true
	saveTasks(t, st, reviewAfter("assign"))
	e.mu.Lock()
	e.concluding["assign"] = step
	e.mu.Unlock()
	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = e.reconcileWorkflows(cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tasks) != 1 {
		t.Fatalf("queue = %+v, want the review kept while its step concludes", cfg.Tasks)
	}
	e.mu.Lock()
	delete(e.concluding, "assign")
	e.mu.Unlock()
	if cfg, err = e.reconcileWorkflows(cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tasks) != 0 {
		t.Fatalf("queue = %+v, want the review dropped once the step is gone without a success", cfg.Tasks)
	}
}

// A chain queued from the terminal belongs to no workflow, yet the Log shows
// it as one: every attempt of the step, the diagnosis of its incident, and
// the job its success released join the workflow of the step's first run.
func TestStepChainSharesOneWorkflow(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC))
	failing := true
	r := &stub{result: func(req executor.Request, _ int) provider.Result {
		if req.Task.ID == "assign" && failing {
			return provider.Result{Status: store.StatusFailed, SessionID: req.SessionID, SessionConfirmed: true, Message: "board API returned 500"}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, r, fc)
	saveTasks(t, st, assignStep(2), reviewAfter("assign"), diagnosisOf("assign"))

	pass(t, e) // attempt 1 fails
	fc.Advance(StepRetryBase)
	pass(t, e) // attempt 2 fails: incident
	pass(t, e) // the diagnosis
	if err := st.UpdateState(func(cur *store.State) error {
		s, _ := cur.Step("assign")
		s.Resolved, s.Incident, s.ResumeNote, s.Failures = s.Incident, nil, "retry now", 0
		cur.SetStep("assign", s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	failing = false
	pass(t, e) // attempt 3 succeeds
	pass(t, e) // the review
	if got := idsOf(r.requests()); !slices.Equal(got, []string{"assign", "assign", "diagnose", "assign", "review"}) {
		t.Fatalf("runs = %v, want the whole chain", got)
	}

	runs, err := st.Runs()
	if err != nil {
		t.Fatal(err)
	}
	first := runs[0].RunID
	for _, run := range runs {
		if run.WorkflowID != first {
			t.Errorf("%s run %s is in workflow %q, want the step's first run %q", run.TaskID, run.RunID, run.WorkflowID, first)
		}
	}
}

// A run joins its step's workflow from the step's own bookkeeping, so it does
// not depend on history: a quiet step's failed run may not be written yet when
// the next tick starts the retry or the handler. A handler that continues
// after its incident was resumed stays where its interrupted run was.
func TestStepWorkflowComesFromTheBookkeeping(t *testing.T) {
	step, handler := assignStep(3), diagnosisOf("assign")
	history := []store.Run{{RunID: "run-7", TaskID: "diagnose", WorkflowID: "run-1", Status: store.StatusRateLimited}}
	cases := []struct {
		name       string
		task       task.Task
		state      store.StepState
		runs       []store.Run
		continuing bool
		want       string
	}{
		{name: "a retry before history has its attempt", task: step,
			state: store.StepState{Attempt: 1, Failures: 1, WorkflowID: "run-1"}, want: "run-1"},
		{name: "a handler before history has the incident's run", task: handler,
			state: store.StepState{Attempt: 2, WorkflowID: "run-1", Incident: &store.Incident{Number: 1, RunID: "run-2", WorkflowID: "run-1"}}, want: "run-1"},
		{name: "a handler continuing after the incident was resumed", task: handler,
			state: store.StepState{Attempt: 2, WorkflowID: "run-1"}, runs: history, continuing: true, want: "run-1"},
		{name: "a first attempt starts its own", task: step, want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := &store.State{}
			st.SetStep("assign", tc.state)
			got := stepRunFor(tc.task, st, []task.Task{step, handler}, func() []store.Run { return tc.runs }, tc.continuing)
			if got.workflowID != tc.want {
				t.Fatalf("workflow = %q, want %q", got.workflowID, tc.want)
			}
		})
	}
}
