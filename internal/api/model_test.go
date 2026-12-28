package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// catalogStub is a ready harness that accepts exactly one model.
type catalogStub struct{ stubAdapter }

func (catalogStub) KnownModels(context.Context, provider.Instance, provider.Host, string) ([]provider.KnownModel, error) {
	return []provider.KnownModel{{ID: "gpt-6.2-sol", Aliases: []string{"sol", "gpt-sol"}}}, nil
}

func TestSavingATaskChecksItsModel(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	reg := provider.NewRegistry(catalogStub{stubAdapter{health: provider.Health{State: provider.HealthReady}}})
	srv := newServerDeps(t, Deps{Store: st, Registry: reg, Providers: provider.NewChecker(reg)})

	body := func(model, prompt string) task.Task {
		return task.Task{ID: "a", Name: "a", Prompt: prompt, WorkingDir: t.TempDir(), Trigger: task.TriggerASAP, Model: model}
	}
	refused := func(r resp) {
		t.Helper()
		if r.Status != http.StatusBadRequest || !strings.Contains(string(r.Body), "gpt-6.2-sol") {
			t.Fatalf("status = %d %s, want 400 naming the valid model", r.Status, r.Body)
		}
	}
	model := func() string {
		t.Helper()
		cfg, err := st.LoadConfig()
		if err != nil || len(cfg.Tasks) != 1 {
			t.Fatalf("tasks = %+v (%v), want one", cfg.Tasks, err)
		}
		return cfg.Tasks[0].Model
	}

	refused(do(t, srv, "POST", "/api/tasks", body("gpt-nope", "p")))
	if r := do(t, srv, "POST", "/api/tasks", body("gpt-6.2-sol", "p")); r.Status != http.StatusCreated {
		t.Fatalf("a valid model = %d %s", r.Status, r.Body)
	}
	refused(do(t, srv, "PUT", "/api/tasks/a", body("gpt-nope", "p")))
	if r := do(t, srv, "PUT", "/api/tasks/a", body("sol", "p")); r.Status != http.StatusOK || model() != "sol" {
		t.Fatalf("a family = %d %s, stored %q, want it kept as given", r.Status, r.Body, model())
	}
	if r := do(t, srv, "PUT", "/api/tasks/a", body("gpt-6.2-sol", "p")); r.Status != http.StatusOK {
		t.Fatalf("back to the full id = %d %s", r.Status, r.Body)
	}
	if got := model(); got != "gpt-6.2-sol" {
		t.Fatalf("model = %q, want the refused save to change nothing", got)
	}

	// A model that has since gone does not stand in the way of another edit.
	if err := st.UpdateConfig(func(cfg *store.Config) error { cfg.Tasks[0].Model = "gone"; return nil }); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
	if r := do(t, srv, "PUT", "/api/tasks/a", body("gone", "new prompt")); r.Status != http.StatusOK {
		t.Fatalf("editing the prompt = %d %s", r.Status, r.Body)
	}
}
