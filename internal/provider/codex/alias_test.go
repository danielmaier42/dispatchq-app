package codex

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/provider"
)

func catalog(slugs ...string) []catalogModel {
	var out []catalogModel
	for _, slug := range slugs {
		out = append(out, catalogModel{Slug: slug})
	}
	return out
}

func TestAliasesNameTheLatestOfTheirFamily(t *testing.T) {
	full := catalog("gpt-6.3-astra", "gpt-6-sol", "gpt-6.2-sol", "gpt-6.10-sol", "gpt-5.6-sol", "gpt-6.1-terra",
		"gpt-7-sol-fast", "gpt-5.1-codex-max", "gpt-daybreak-blue-latest", "gpt-5.5", "codex-auto-review")
	hidden := catalogModel{Slug: "gpt-7-sol", Visibility: "hide"}
	for _, tc := range []struct {
		why, name string
		catalog   []catalogModel
		want      string // empty when the name stands for nothing
	}{
		{"family", "sol", full, "gpt-6.10-sol"},
		{"both spellings", "gpt-sol", full, "gpt-6.10-sol"},
		{"any case", "GPT-Sol", full, "gpt-6.10-sol"},
		{"surrounding space", " sol ", full, "gpt-6.10-sol"},
		{"another family", "terra", full, "gpt-6.1-terra"},
		{"a family of two words", "codex-max", full, "gpt-5.1-codex-max"},
		{"versions are numbers", "sol", catalog("gpt-9.9.9-sol", "gpt-10-sol"), "gpt-10-sol"},
		{"a third component", "sol", catalog("gpt-6.2.1-sol", "gpt-6.2-sol"), "gpt-6.2.1-sol"},
		{"an exact id wins", "sol", catalog("gpt-6-sol", "sol"), "sol"},
		{"an exact id wins in the long spelling", "gpt-sol", catalog("gpt-6-sol", "gpt-sol"), "gpt-sol"},
		{"a full id", "gpt-5.6-sol", full, "gpt-5.6-sol"},
		{"a full id in any case", "GPT-6-SOL", full, "gpt-6-sol"},
		{"an id without a version", "gpt-daybreak-blue-latest", full, "gpt-daybreak-blue-latest"},
		{"no such family", "nova", full, ""},
		{"no family at all", "gpt", full, ""},
		{"a hidden release is not the latest", "sol", append(catalog("gpt-6-sol"), hidden), "gpt-6-sol"},
		{"a hidden release by its id", "gpt-7-sol", []catalogModel{hidden}, "gpt-7-sol"},
		{"only hidden releases", "sol", []catalogModel{hidden}, ""},
	} {
		t.Run(tc.why, func(t *testing.T) {
			got, ok := provider.FindModel(known(tc.catalog), tc.name)
			if got.ID != tc.want || ok != (tc.want != "") {
				t.Fatalf("FindModel(%q) = %q, %v, want %q", tc.name, got.ID, ok, tc.want)
			}
		})
	}
}

func (f *fixture) adapter() *Adapter {
	a := newAdapter("")
	a.now = func() time.Time { return testNow }
	return a
}

// TestResolveModelOnTheAccountsCatalog: signed in with ChatGPT on OpenAI's own
// endpoint the catalog decides, and a name it lacks fails before the CLI starts.
func TestResolveModelOnTheAccountsCatalog(t *testing.T) {
	f := newFixture(t)
	for name, want := range map[string]string{
		"sol": "gpt-7-sol", "gpt-sol": "gpt-7-sol", "GPT-SOL": "gpt-7-sol", " sol": "gpt-7-sol",
		"gpt-reserve": "gpt-reserve", // hidden, and accepted by its exact name
		"":            "", "gpt-77-unheard-of": "gpt-77-unheard-of",
	} {
		got, err := f.adapter().ResolveModel(context.Background(), f.inst, f, f.workDir, name)
		if err != nil || got != want {
			t.Errorf("ResolveModel(%q) = %q, %v, want %q", name, got, err, want)
		}
	}
	for _, name := range []string{"nova", "gpt-nope", "mistral"} {
		_, err := f.adapter().ResolveModel(context.Background(), f.inst, f, f.workDir, name)
		if err == nil || !strings.Contains(err.Error(), `"`+name+`"`) || !strings.Contains(err.Error(), `"Codex"`) {
			t.Errorf("err = %v, want it to name %q and the provider", err, name)
		}
	}
}

// TestResolveModelLeavesAnotherEndpointAlone: names there are its own. None is
// refused, and one that looks like an alias is not rewritten.
func TestResolveModelLeavesAnotherEndpointAlone(t *testing.T) {
	for name, setup := range map[string]func(t *testing.T, f *fixture){
		"a custom model provider": func(t *testing.T, f *fixture) {
			f.config(t, `model_provider = "ollama"`, "codex-home", "config.toml")
		},
		"a profile": func(t *testing.T, f *fixture) { f.config(t, `profile = "work"`, "codex-home", "config.toml") },
		"a project with a model provider": func(t *testing.T, f *fixture) {
			f.config(t, `model_provider = "ollama"`, "home", "work", "project", ".codex", "config.toml")
		},
		"an API key": func(_ *testing.T, f *fixture) {
			f.probes["login status"] = "Logged in using an API key - sk-***"
		},
		"a configuration that cannot be read": func(t *testing.T, f *fixture) {
			f.config(t, `model_provider = `, "codex-home", "config.toml")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setup(t, f)
			for _, model := range []string{"sol", "gpt-sol", "Sol", "mistral", "gpt-oss", "gpt-6-sol "} {
				got, err := f.adapter().ResolveModel(context.Background(), f.inst, f, f.workDir, model)
				if err != nil || got != model {
					t.Errorf("ResolveModel(%q) = %q, %v, want it untouched", model, got, err)
				}
			}
		})
	}
}

// TestResolveModelWithoutALiveCatalog: the best list there is gives the alias
// its meaning, but only the live one may refuse a name.
func TestResolveModelWithoutALiveCatalog(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  string
	}{
		{"an old catalog", func(t *testing.T, f *fixture) { f.fetched(t, time.Hour) }, "gpt-7-sol"},
		{"only the bundled one", func(_ *testing.T, f *fixture) {
			delete(f.probes, "debug models")
			f.probes["debug models --bundled"] = `{"models":[{"slug":"gpt-5-sol"}]}`
		}, "gpt-5-sol"},
		{"none at all", func(_ *testing.T, f *fixture) { delete(f.probes, "debug models") }, "gpt-6.2-sol"},
		{"a login that cannot be read", func(_ *testing.T, f *fixture) { delete(f.probes, "login status") }, "gpt-6.2-sol"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(t, f)
			for name, want := range map[string]string{"sol": tc.want, "gpt-sol": tc.want, "nova": "nova"} {
				got, err := f.adapter().ResolveModel(context.Background(), f.inst, f, f.workDir, name)
				if err != nil || got != want {
					t.Errorf("ResolveModel(%q) = %q, %v, want %q", name, got, err, want)
				}
			}
		})
	}
}

// TestResolveModelFollowsAnUpdatedCatalog: a recurring task gets a new release
// without a restart of the daemon.
func TestResolveModelFollowsAnUpdatedCatalog(t *testing.T) {
	f := newFixture(t)
	a := f.adapter()
	for _, want := range []string{"gpt-7-sol", "gpt-8-sol"} {
		f.probes["debug models"] = `{"models":[{"slug":"` + want + `"}]}`
		f.fetched(t, 0)
		if got, err := a.ResolveModel(context.Background(), f.inst, f, f.workDir, "sol"); err != nil || got != want {
			t.Fatalf("ResolveModel = %q, %v, want %q", got, err, want)
		}
	}
}

// TestResolveModelAsksNothingForAFullID: a run that names its model does not
// pay for a catalog question.
func TestResolveModelAsksNothingForAFullID(t *testing.T) {
	p := &fakeProber{}
	for _, model := range []string{"", "gpt-5.6-sol", "gpt-77-unheard-of"} {
		if _, err := newAdapter("").ResolveModel(context.Background(), instance(fakeBinary(t)), provider.NativeHost{Prober: p}, "", model); err != nil {
			t.Error(err)
		}
	}
	if len(p.cmds) != 0 {
		t.Errorf("the CLI was asked: %+v", p.cmds)
	}
}

// TestTheMenuIsWhatSavingAccepts: the live catalog without its hidden models and
// without the ones only the binary bundles, led by the aliases.
func TestTheMenuIsWhatSavingAccepts(t *testing.T) {
	const bundled = `{"models":[{"slug":"gpt-5.5","display_name":"GPT-5.5"},{"slug":"gpt-6-sol"},{"slug":"gpt-hush","visibility":"hide"}]}`
	latest := provider.Model{ID: "sol", Label: "Sol (latest)"}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, f *fixture)
		want  []provider.Model
	}{
		{"signed in", func(*testing.T, *fixture) {}, []provider.Model{latest, {ID: "gpt-7-sol", Label: "gpt-7-sol"}}},
		{"no live catalog", func(_ *testing.T, f *fixture) { delete(f.probes, "debug models") },
			[]provider.Model{latest, {ID: "gpt-5.5", Label: "GPT-5.5"}, {ID: "gpt-6-sol", Label: "gpt-6-sol"}}},
		// No alias is resolved there, so none is offered.
		{"another endpoint", func(t *testing.T, f *fixture) {
			f.config(t, `model_provider = "ollama"`, "codex-home", "config.toml")
		}, []provider.Model{{ID: "gpt-5.5", Label: "GPT-5.5"}, {ID: "gpt-6-sol", Label: "gpt-6-sol"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.probes["debug models --bundled"] = bundled
			tc.setup(t, f)
			if got := f.adapter().ListModels(context.Background(), f.inst, f); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("menu = %+v, want %+v", got, tc.want)
			}
		})
	}
}
