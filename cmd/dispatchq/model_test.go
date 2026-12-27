package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielmaier42/claudeq/internal/app"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// catalogAdapter is a ready harness that accepts exactly two models.
type catalogAdapter struct{ stubAdapter }

func (catalogAdapter) KnownModels(context.Context, provider.Instance, provider.Host) ([]provider.KnownModel, bool) {
	return []provider.KnownModel{{ID: "gpt-6.2-astra"}, {ID: "gpt-6.2-sol"}}, true
}

func withCatalog(t *testing.T) {
	t.Helper()
	previous := newProviderChecker
	newProviderChecker = func() *provider.Checker {
		return provider.NewChecker(provider.NewRegistry(catalogAdapter{stubAdapter{health: providerReady}}))
	}
	t.Cleanup(func() { newProviderChecker = previous })
}

func wantModelRefused(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), `model "sol" is not available`) ||
		!strings.Contains(err.Error(), "gpt-6.2-sol, gpt-6.2-astra") {
		t.Fatalf("err = %v, want the model refused with the valid ids", err)
	}
}

func storedTasks(t *testing.T, st *store.Store) []task.Task {
	t.Helper()
	cfg, err := st.LoadConfig()
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg.Tasks
}

func TestNewTasksAreRefusedForAnUnknownModel(t *testing.T) {
	withCatalog(t)
	exported := filepath.Join(t.TempDir(), "shared.dispatchq")
	src := newTestStore(t)
	if err := app.AddTask(src, baseTask()); err != nil {
		t.Fatal(err)
	}
	if err := cmdExport(src, []string{"nightly", "--out", exported}); err != nil {
		t.Fatalf("cmdExport: %v", err)
	}
	dir := t.TempDir()
	for name, file := range map[string]func(st *store.Store, model string) error{
		"add": func(st *store.Store, model string) error {
			return cmdAdd(st, []string{"--id", "a", "--prompt", "p", "--dir", dir, "--model", model})
		},
		"queue": func(st *store.Store, model string) error {
			return cmdQueue(st, []string{"--prompt", "p", "--dir", dir, "--model", model})
		},
		"import": func(st *store.Store, model string) error {
			return cmdImport(st, []string{exported, "--model", model})
		},
	} {
		t.Run(name, func(t *testing.T) {
			st := newTestStore(t)
			wantModelRefused(t, file(st, "sol"))
			if got := storedTasks(t, st); len(got) != 0 {
				t.Fatalf("a refused task must not be stored, got %+v", got)
			}
			if err := file(st, "gpt-6.2-sol"); err != nil {
				t.Fatalf("a valid model: %v", err)
			}
			if got := storedTasks(t, st); len(got) != 1 || got[0].Model != "gpt-6.2-sol" {
				t.Fatalf("tasks = %+v, want the one with the valid model", got)
			}
		})
	}
}

// TestQueueChecksTheInheritedProvider: only the calling task says what the new
// one runs on.
func TestQueueChecksTheInheritedProvider(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	if err := app.AddProvider(st, newProviderChecker().Registry, provider.Instance{
		ID: "second", Kind: provider.KindClaudeCode, Name: "second", Enabled: true,
	}); err != nil {
		t.Fatalf("AddProvider: %v", err)
	}
	t.Setenv(executor.EnvParentTask, `{"id":"parent","name":"Parent","provider":"second","working_dir":"/r"}`)
	err := cmdQueue(st, []string{"--prompt", "p", "--model", "sol"})
	wantModelRefused(t, err)
	if !strings.Contains(err.Error(), `provider "second"`) {
		t.Fatalf("err = %v, want the inherited provider named", err)
	}
}

func TestEditChecksAChosenModelOnly(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	stale := baseTask()
	stale.Model = "gone"
	if err := app.AddTask(st, stale); err != nil {
		t.Fatal(err)
	}

	wantModelRefused(t, cmdEdit(st, []string{"nightly", "--model", "sol"}))
	if got := storedTasks(t, st)[0]; got.Model != "gone" {
		t.Fatalf("model = %q, want the refused edit to change nothing", got.Model)
	}
	// A task whose model has since gone can still be edited otherwise.
	if err := cmdEdit(st, []string{"nightly", "--prompt", "new"}); err != nil {
		t.Fatalf("editing the prompt: %v", err)
	}
	if err := cmdEdit(st, []string{"nightly", "--model", ""}); err != nil {
		t.Fatalf("back to the default model: %v", err)
	}
}

func TestEditorDocumentChecksAChosenModel(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	orig := baseTask()
	if err := app.AddTask(st, orig); err != nil {
		t.Fatal(err)
	}
	before, err := encodeTaskDoc(orig)
	if err != nil {
		t.Fatal(err)
	}
	edited := orig
	edited.Model = "sol"
	after, err := encodeTaskDoc(edited)
	if err != nil {
		t.Fatal(err)
	}
	wantModelRefused(t, applyEditedDoc(st, orig, before, after))
	if got := storedTasks(t, st)[0]; got.Model != orig.Model {
		t.Fatalf("model = %q, want it unchanged", got.Model)
	}
}
