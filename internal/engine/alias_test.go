//go:build !windows

package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/clock"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/provider/codex"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// fakeCodexCLI answers the readiness and catalog questions; a run answers with
// the model it was started on.
const fakeCodexCLI = `#!/bin/sh
case "$1" in
  --version) echo 'codex-cli 1.0.0'; exit 0 ;;
  login) echo 'Logged in using ChatGPT'; exit 0 ;;
  debug) echo '{"models":[{"slug":"gpt-6-sol"},{"slug":"gpt-6.2-sol"},{"slug":"gpt-6.3-astra"}]}'; exit 0 ;;
esac
while [ $# -gt 0 ]; do
  if [ "$1" = --model ]; then model=$2; fi
  shift
done
echo '{"type":"thread.started","thread_id":"thread-1"}'
echo '{"type":"item.completed","item":{"id":"i","type":"agent_message","text":"'"$model"'"}}'
echo '{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}'
`

// TestEveryModelSettingReachesTheResolver: wherever the alias was configured,
// the Codex CLI gets the full id and history says which one.
func TestEveryModelSettingReachesTheResolver(t *testing.T) {
	for _, name := range []string{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL"} {
		t.Setenv(name, "") // each would make it another endpoint
	}
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte(fakeCodexCLI), 0o755); err != nil { //nolint:gosec // a test stand-in that must be executable
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name           string
		setup          func(cfg *store.Config, tk *task.Task)
		limited        bool
		wantOn, wantID string
	}{
		{name: "task", wantOn: "first", wantID: "gpt-6.2-sol",
			setup: func(_ *store.Config, tk *task.Task) { tk.Model = "sol" }},
		{name: "provider default", wantOn: "first", wantID: "gpt-6.2-sol",
			setup: func(cfg *store.Config, _ *task.Task) { cfg.Providers[0].DefaultModel = "gpt-sol" }},
		{name: "fallback model", limited: true, wantOn: "second", wantID: "gpt-6.3-astra",
			setup: func(cfg *store.Config, tk *task.Task) {
				tk.Model = "gpt-6-sol"
				cfg.Providers[0].FallbackProvider, cfg.Providers[0].FallbackModel = "second", "astra"
			}},
		{name: "pool member default", limited: true, wantOn: "second", wantID: "gpt-6.3-astra",
			setup: func(cfg *store.Config, tk *task.Task) {
				cfg.Providers[1].DefaultModel = "astra"
				cfg.Pools = []store.Pool{{ID: "pool", Members: []store.PoolMember{{Provider: "first"}, {Provider: "second"}}}}
				tk.Provider, tk.Pool = "", "pool"
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := clock.NewFake(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
			registry := provider.NewRegistry(codex.New())
			e, st := newTestEngine(t, &executor.Executor{Registry: registry}, fc)
			e.providers = &provider.Checker{Registry: registry, TTL: time.Nanosecond}
			codexProvider := func(id string) store.Provider {
				return store.Provider{ID: id, Kind: string(provider.KindCodex), Name: id, BinaryPath: bin, ConfigDir: t.TempDir(), Enabled: true}
			}
			tk := asapTask("a", false)
			tk.WorkingDir, tk.Provider = t.TempDir(), "first"
			cfg := store.Config{Providers: []store.Provider{codexProvider("first"), codexProvider("second")}}
			tc.setup(&cfg, &tk)
			cfg.Tasks = []task.Task{tk}
			if err := st.SaveConfig(cfg); err != nil {
				t.Fatal(err)
			}
			if tc.limited {
				e.gates.For("first").BlockFor(time.Hour)
			}
			pass(t, e)
			run := latestRun(t, st, "run-1")
			if run.Provider.ID != tc.wantOn || run.FinalOutput != tc.wantID || run.Provider.ModelName() != tc.wantID {
				t.Fatalf("ran on %q with %q (%s %s), recorded %q; want %q with %q",
					run.Provider.ID, run.FinalOutput, run.Status, run.Error, run.Provider.ModelName(), tc.wantOn, tc.wantID)
			}
		})
	}
}

// aliasRunner stands in for an executor that resolves the alias "sol" to
// whatever release is the latest at the start of a run.
func aliasRunner(latest *string, results ...provider.Result) *stub {
	return &stub{result: func(req executor.Request, n int) provider.Result {
		resolved := ""
		if req.Model == "sol" {
			resolved = *latest
		}
		req.Started(4711, resolved)
		res := results[min(n, len(results))-1]
		res.SessionID, res.SessionConfirmed = "thread-1", true
		return res
	}}
}

// TestAContinuedSessionKeepsItsModel: "latest" is decided when a session
// starts. A release that comes out while it waits must not change the model in
// the middle of the conversation, however the session comes to continue and
// however often.
func TestAContinuedSessionKeepsItsModel(t *testing.T) {
	limited := provider.Result{Status: store.StatusRateLimited, RetryAfter: time.Minute}
	failed := provider.Result{Status: store.StatusFailed, Message: "no"}
	for _, tc := range []struct {
		name  string
		pause provider.Result
		tk    task.Task
		// between runs while the session waits, after the first pause.
		between func(t *testing.T, e *Engine, st *store.Store)
		want    []string
	}{
		{name: "after a limit, twice", pause: limited, tk: asapTask("a", false), want: []string{"sol", "gpt-6.2-sol", "gpt-6.2-sol"}},
		{name: "as a workflow step", pause: failed, tk: func() task.Task { tk := assignStep(5); tk.ID = "a"; return tk }(),
			want: []string{"sol", "gpt-6.2-sol", "gpt-6.2-sol"}},
		{name: "after DispatchQ cut it off", pause: limited, tk: asapTask("a", false),
			between: func(t *testing.T, e *Engine, st *store.Store) {
				if err := st.UpdateState(func(s *store.State) error { s.ClearPendingResume("a"); return nil }); err != nil {
					t.Fatal(err)
				}
				if !e.resumeAfterInterrupt(asapTask("a", false), latestRun(t, st, "run-1"), store.DefaultProviderID, true) {
					t.Fatal("the cut-off session was not kept")
				}
			}, want: []string{"sol", "gpt-6.2-sol", "gpt-6.2-sol"}},
		{name: "but not against a model the task was given since", pause: limited, tk: asapTask("a", false),
			between: func(t *testing.T, _ *Engine, st *store.Store) {
				if err := st.UpdateConfig(func(c *store.Config) error { c.Tasks[0].Model = "gpt-6.1-terra"; return nil }); err != nil {
					t.Fatal(err)
				}
			}, want: []string{"sol", "gpt-6.1-terra", "gpt-6.1-terra"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := clock.NewFake(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
			latest := "gpt-6.2-sol"
			r := aliasRunner(&latest, tc.pause, tc.pause, provider.Result{Status: store.StatusSuccess})
			e, st := newTestEngine(t, r, fc)
			tc.tk.Model = "sol"
			saveTasks(t, st, tc.tk)

			pass(t, e)
			latest = "gpt-6.3-sol"
			if tc.between != nil {
				tc.between(t, e, st)
			}
			for range 2 {
				fc.Advance(time.Hour)
				pass(t, e)
			}

			reqs := r.requests()
			if len(reqs) != len(tc.want) {
				t.Fatalf("%d runs, want %d", len(reqs), len(tc.want))
			}
			for i, want := range tc.want {
				if reqs[i].Model != want || reqs[i].Resume != (i > 0) {
					t.Errorf("run %d: model %q resume %v, want %q", i+1, reqs[i].Model, reqs[i].Resume, want)
				}
			}
			if got := latestRun(t, st, "run-2").Provider.ModelName(); got != tc.want[1] {
				t.Errorf("run 2 recorded %q, want %q", got, tc.want[1])
			}
		})
	}
}

// TestAFreshRunFollowsTheLatest: the model of a finished session binds nothing.
func TestAFreshRunFollowsTheLatest(t *testing.T) {
	fc := clock.NewFake(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
	latest := "gpt-6.2-sol"
	r := aliasRunner(&latest, provider.Result{Status: store.StatusSuccess})
	e, st := newTestEngine(t, r, fc)
	tk := asapTask("a", false)
	tk.Trigger, tk.Cron, tk.Model = task.TriggerCron, "0 3 * * *", "sol"
	saveTasks(t, st, tk)
	for _, want := range []string{"gpt-6.2-sol", "gpt-6.3-sol"} {
		latest = want
		if err := e.RunTaskNow(context.Background(), "a"); err != nil {
			t.Fatal(err)
		}
		runs, _ := st.Runs()
		if got := runs[len(runs)-1].Provider.ModelName(); got != want {
			t.Fatalf("ran on %q, want %q", got, want)
		}
	}
}

// TestARunningRunShowsTheResolvedModel: the runs in flight name it at once, also
// when the process cannot be recorded for a later daemon (as on Windows, which
// records none).
func TestARunningRunShowsTheResolvedModel(t *testing.T) {
	for name, recorded := range map[string]*fakeProcs{"recorded": nil, "not recorded": newFakeProcs()} {
		t.Run(name, func(t *testing.T) {
			fc := clock.NewFake(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC))
			r := &startedStub{pid: 4711, procs: newFakeProcs(), block: make(chan struct{})}
			e, st := newTestEngine(t, r, fc)
			e.procs = r.procs
			if recorded != nil {
				e.procs = recorded // knows no process, so nothing is written down
			}
			saveTasks(t, st, asapTask("a", false))
			if err := e.Tick(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { close(r.block); e.WaitIdle() })
			waitFor(t, func() bool {
				runs := e.ActiveRuns()
				return len(runs) == 1 && runs[0].Provider.ModelName() == "full-model-id"
			})
		})
	}
}
