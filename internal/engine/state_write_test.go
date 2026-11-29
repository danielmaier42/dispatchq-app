//go:build unix

package engine

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/clock"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/store"
)

// stateOutage makes state.json unreadable and unwritable the way a system out
// of file handles or a full disk does, until it is lifted: the path is taken by
// a non-empty directory, so reading it and renaming a new copy onto it fail.
type stateOutage struct {
	t      *testing.T
	path   string
	aside  string
	mu     sync.Mutex
	active bool
}

func newStateOutage(t *testing.T, st *store.Store) *stateOutage {
	return &stateOutage{
		t:     t,
		path:  filepath.Join(st.Home(), "state.json"),
		aside: filepath.Join(t.TempDir(), "state.json"),
	}
}

func (o *stateOutage) start() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.active {
		return
	}
	if err := os.Rename(o.path, o.aside); err != nil && !os.IsNotExist(err) {
		o.t.Error(err)
		return
	}
	if err := os.MkdirAll(filepath.Join(o.path, "busy"), 0o755); err != nil {
		o.t.Error(err)
		return
	}
	o.active = true
}

func (o *stateOutage) lift() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.active {
		return
	}
	if err := os.RemoveAll(o.path); err != nil {
		o.t.Error(err)
		return
	}
	if err := os.Rename(o.aside, o.path); err != nil && !os.IsNotExist(err) {
		o.t.Error(err)
		return
	}
	o.active = false
}

// outageAfterRun is a Runner that starts a state outage as its run ends,
// before the engine writes down what the run's end means for its task.
type outageAfterRun struct {
	Runner
	outage *stateOutage
}

func (r outageAfterRun) Run(ctx context.Context, req executor.Request) (provider.Result, error) {
	res, err := r.Runner.Run(ctx, req)
	r.outage.start()
	return res, err
}

// The pause of a rate-limited one-shot is written while state.json briefly
// cannot be written. It took one attempt and dropped the failure: the session
// waiting to continue was lost, so when the limit reset the job started over
// in a fresh session and did its work a second time. The write is tried again,
// and the job continues its session.
func TestARateLimitPauseSurvivesATransientStateWriteFailure(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	inner := &stub{result: func(req executor.Request, call int) provider.Result {
		if call == 1 {
			return provider.Result{Status: store.StatusRateLimited, SessionID: req.SessionID, RetryAfter: time.Hour}
		}
		return provider.Result{Status: store.StatusSuccess, SessionID: req.SessionID}
	}}
	e, st := newTestEngine(t, nil, fc)
	outage := newStateOutage(t, st)
	e.run = outageAfterRun{Runner: inner, outage: outage}
	st.SetRetrySleep(func(time.Duration) { outage.lift() })
	saveTasks(t, st, asapTask("a", false))

	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.WaitIdle()
	outage.lift()
	e.run = inner

	s, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := s.PendingResume("a"); !ok || p.SessionID != "sess-1" {
		t.Fatalf("pending resume = %+v, %v; want session sess-1 waiting for the reset", p, ok)
	}

	fc.Advance(time.Hour + time.Minute)
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.WaitIdle()
	reqs := inner.requests()
	if len(reqs) != 2 {
		t.Fatalf("runs = %d, want the paused run and its continuation", len(reqs))
	}
	if !reqs[1].Resume || reqs[1].SessionID != "sess-1" {
		t.Fatalf("second run resume=%v session=%q, want a resume of sess-1", reqs[1].Resume, reqs[1].SessionID)
	}
	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.WaitIdle()
	if n := len(inner.requests()); n != 2 {
		t.Fatalf("runs after the job finished = %d, want 2", n)
	}
}

// A one-shot a daemon restart cut off plans the continuation of its session
// while state.json briefly cannot be written. It took one attempt and, on its
// failure, retired the task: the half-done job left the queue and was never
// finished. The write is tried again, and the session continues.
func TestAnInterruptedOneShotSurvivesATransientStateWriteFailure(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	inner := &ctxStub{}
	e, st := newTestEngine(t, nil, fc)
	outage := newStateOutage(t, st)
	e.run = outageAfterRun{Runner: inner, outage: outage}
	st.SetRetrySleep(func(time.Duration) { outage.lift() })
	saveTasks(t, st, asapTask("q", false))

	if err := e.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return inner.activeStarted() == 1 })
	e.runCancel() // what drain does once ShutdownGrace has passed
	e.WaitIdle()
	outage.lift()

	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Tasks) != 1 {
		t.Fatal("the cut-off one-shot left the queue; its work is lost")
	}
	s, err := st.LoadState()
	if err != nil {
		t.Fatal(err)
	}
	if s.IsCompletedOnce("q") {
		t.Fatal("the cut-off one-shot is marked completed")
	}
	if p, ok := s.PendingResume("q"); !ok || p.SessionID != "sess-1" || !p.AfterInterrupt {
		t.Fatalf("pending resume = %+v, %v; want session sess-1 after an interruption", p, ok)
	}
}
