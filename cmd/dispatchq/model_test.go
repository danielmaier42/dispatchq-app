package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/danielmaier42/claudeq/internal/app"
	"github.com/danielmaier42/claudeq/internal/bundle"
	"github.com/danielmaier42/claudeq/internal/executor"
	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/store"
	"github.com/danielmaier42/claudeq/internal/task"
)

// catalogAdapter is a ready harness that accepts exactly two models.
type catalogAdapter struct{ stubAdapter }

func (catalogAdapter) KnownModels(context.Context, provider.Instance, provider.Host, string) ([]provider.KnownModel, error) {
	return []provider.KnownModel{{ID: "gpt-6.2-astra"}, {ID: "gpt-6.2-sol", Aliases: []string{"sol", "gpt-sol"}}}, nil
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
	if err == nil || !strings.Contains(err.Error(), `model "gpt-nope" is not available`) ||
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
			wantModelRefused(t, file(st, "gpt-nope"))
			if got := storedTasks(t, st); len(got) != 0 {
				t.Fatalf("a refused task must not be stored, got %+v", got)
			}
			for _, valid := range []string{"gpt-6.2-sol", "sol", "gpt-sol"} {
				st := newTestStore(t)
				if err := file(st, valid); err != nil {
					t.Fatalf("model %s: %v", valid, err)
				}
				if got := storedTasks(t, st); len(got) != 1 || got[0].Model != valid {
					t.Fatalf("tasks = %+v, want the one with %s as given", got, valid)
				}
			}
		})
	}
}

// TestQueueChecksTheInheritedProvider: only the calling task says what the new
// one runs on.
func TestQueueChecksTheInheritedProvider(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	addSecondProvider(t, st)
	t.Setenv(executor.EnvParentTask, `{"id":"parent","name":"Parent","provider":"second","working_dir":"/r"}`)
	err := cmdQueue(st, []string{"--prompt", "p", "--model", "gpt-nope"})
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

	wantModelRefused(t, cmdEdit(st, []string{"nightly", "--model", "gpt-nope"}))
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
	edited.Model = "gpt-nope"
	after, err := encodeTaskDoc(edited)
	if err != nil {
		t.Fatal(err)
	}
	wantModelRefused(t, applyEditedDoc(st, orig, before, after))
	if got := storedTasks(t, st)[0]; got.Model != orig.Model {
		t.Fatalf("model = %q, want it unchanged", got.Model)
	}
}

// addSecondProvider configures another instance of the stub harness.
func addSecondProvider(t *testing.T, st *store.Store) {
	t.Helper()
	if err := app.AddProvider(st, newProviderChecker().Registry, provider.Instance{
		ID: "second", Kind: provider.KindClaudeCode, Name: "second", Enabled: true,
	}); err != nil {
		t.Fatalf("AddProvider: %v", err)
	}
}

// TestEditProviderAloneDropsTheModel: the old provider's model is cleared, so
// there is nothing to refuse.
func TestEditProviderAloneDropsTheModel(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	addSecondProvider(t, st)
	stale := baseTask()
	stale.Model = "gone"
	if err := app.AddTask(st, stale); err != nil {
		t.Fatal(err)
	}
	wantModelRefused(t, cmdEdit(st, []string{"nightly", "--provider", "second", "--model", "gpt-nope"}))
	if err := cmdEdit(st, []string{"nightly", "--provider", "second"}); err != nil {
		t.Fatalf("edit --provider: %v", err)
	}
	if got := storedTasks(t, st)[0]; got.Provider != "second" || got.Model != "" {
		t.Fatalf("task = %+v, want the new provider and its default model", got)
	}
}

func TestImportProviderChecksTheModelThere(t *testing.T) {
	withCatalog(t)
	st := newTestStore(t)
	addSecondProvider(t, st)
	path := writeBundle(t, bundle.ProviderHint{Kind: store.DefaultProviderKind, Model: "gone"})

	err := cmdImport(st, []string{path, "--provider", "second", "--model", "gpt-nope"})
	wantModelRefused(t, err)
	if !strings.Contains(err.Error(), `provider "second"`) {
		t.Fatalf("err = %v, want the named provider", err)
	}
	// Without --model the exporter's model stays behind.
	if err := cmdImport(st, []string{path, "--provider", "second"}); err != nil {
		t.Fatalf("import --provider: %v", err)
	}
	if got := storedTasks(t, st); len(got) != 1 || got[0].Provider != "second" || got[0].Model != "" {
		t.Fatalf("tasks = %+v, want one on the new provider's default model", got)
	}
}

// uncheckableAdapter should know its models, but cannot get at them.
type uncheckableAdapter struct{ stubAdapter }

func (uncheckableAdapter) KnownModels(context.Context, provider.Instance, provider.Host, string) ([]provider.KnownModel, error) {
	return nil, errors.New("catalog not available")
}

// TestAnUncheckedModelIsPointedOut: the task is stored, and whoever queued it
// learns on stderr that the name was not verified.
func TestAnUncheckedModelIsPointedOut(t *testing.T) {
	previous, stderr := newProviderChecker, os.Stderr
	t.Cleanup(func() { newProviderChecker, os.Stderr = previous, stderr })
	newProviderChecker = func() *provider.Checker {
		return provider.NewChecker(provider.NewRegistry(uncheckableAdapter{stubAdapter{health: providerReady}}))
	}
	captured := filepath.Join(t.TempDir(), "stderr")
	f, err := os.Create(captured)
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = f
	st := newTestStore(t)
	err = cmdQueue(st, []string{"--prompt", "p", "--dir", t.TempDir(), "--model", "gpt-nope"})
	os.Stderr = stderr
	_ = f.Close()
	if err != nil || len(storedTasks(t, st)) != 1 {
		t.Fatalf("err = %v, want the task stored", err)
	}
	got, err := os.ReadFile(captured)
	want := "warning: model \"gpt-nope\" could not be checked on provider \"claude\" (catalog not available)\n"
	if err != nil || string(got) != want {
		t.Fatalf("stderr = %q (%v), want %q", got, err, want)
	}
}
