package codex

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/provider"
)

// modelProber answers by the whole argument list, because the live and the
// bundled catalog differ only in a flag.
type modelProber map[string]string

func (p modelProber) Probe(_ context.Context, c provider.Command) ([]byte, error) {
	out, ok := p[strings.Join(c.Args, " ")]
	if !ok {
		return nil, errors.New("exit status 1")
	}
	return []byte(out), nil
}

func signedIn() modelProber {
	return modelProber{
		"login status": "Logged in using ChatGPT\n",
		"debug models": `{"models":[{"slug":"gpt-7-sol","visibility":"list"},{"slug":"gpt-reserve","visibility":"hide"}]}`,
	}
}

// testNow is the time the catalog tests run at.
var testNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// fixture is one Codex installation in a directory of its own. Files outside it
// do not exist for the adapter, so the computer running the test has no say.
type fixture struct {
	provider.NativeHost
	root    string
	probes  modelProber
	inst    provider.Instance
	workDir string
}

func (f *fixture) ReadFile(ctx context.Context, path string, limit int64) ([]byte, error) {
	if !strings.HasPrefix(path, f.root+string(filepath.Separator)) {
		return nil, fs.ErrNotExist
	}
	return f.NativeHost.ReadFile(ctx, path, limit)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	for _, name := range endpointEnv {
		t.Setenv(name, "")
	}
	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	p := signedIn()
	f := &fixture{NativeHost: provider.NativeHost{Prober: p}, root: root, probes: p,
		inst: instance(fakeBinary(t)), workDir: filepath.Join(home, "work", "project")}
	f.inst.ConfigDir = filepath.Join(root, "codex-home")
	f.fetched(t, time.Minute)
	return f
}

// fetched writes the cache of a catalog that Codex got age ago.
func (f *fixture) fetched(t *testing.T, age time.Duration) {
	t.Helper()
	writeFile(t, filepath.Join(f.inst.ConfigDir, modelsCacheFile), fmt.Sprintf(`{"fetched_at":%q,%s`,
		testNow.Add(-age).Format(time.RFC3339Nano), strings.TrimPrefix(f.probes["debug models"], "{")))
}

func (f *fixture) config(t *testing.T, content string, elem ...string) {
	t.Helper()
	writeFile(t, filepath.Join(append([]string{f.root}, elem...)...), content)
}

func (f *fixture) knownModels() ([]provider.KnownModel, error) {
	a := newAdapter("")
	a.now = func() time.Time { return testNow }
	return a.KnownModels(context.Background(), f.inst, f, f.workDir)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestKnownModelsIsTheLiveCatalog(t *testing.T) {
	got, err := newFixture(t).knownModels()
	want := []provider.KnownModel{{ID: "gpt-7-sol"}, {ID: "gpt-reserve", Hidden: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %+v, %v, want %+v", got, err, want)
	}
}

// TestKnownModelsFollowsAnUpdatedCatalog: the suggestion list is remembered for
// the daemon's lifetime, but a stale list must never refuse a new model.
func TestKnownModelsFollowsAnUpdatedCatalog(t *testing.T) {
	f, a := newFixture(t), newAdapter("")
	a.now = func() time.Time { return testNow }
	a.ListModels(context.Background(), f.inst, f)
	if _, err := a.KnownModels(context.Background(), f.inst, f, f.workDir); err != nil {
		t.Fatal(err)
	}
	f.probes["debug models"] = `{"models":[{"slug":"gpt-8-sol"}]}`
	f.fetched(t, 0)
	got, err := a.KnownModels(context.Background(), f.inst, f, f.workDir)
	if err != nil || len(got) != 1 || got[0].ID != "gpt-8-sol" {
		t.Fatalf("models = %+v, %v, want the updated catalog", got, err)
	}
}

// TestKnownModelsClaimsNothingAboutAnotherEndpoint: these are never checked, so
// there is no failure to report either.
func TestKnownModelsClaimsNothingAboutAnotherEndpoint(t *testing.T) {
	const local = `model_provider = "local"`
	for name, setup := range map[string]func(t *testing.T, f *fixture){
		"an API key login": func(_ *testing.T, f *fixture) {
			f.probes["login status"] = "Logged in using an API key - sk-***"
		},
		"a custom model provider": func(t *testing.T, f *fixture) { f.config(t, local, "codex-home", "config.toml") },
		"a managed configuration": func(t *testing.T, f *fixture) { f.config(t, local, "codex-home", "managed_config.toml") },
		"a profile":               func(t *testing.T, f *fixture) { f.config(t, `profile = "work"`, "codex-home", "config.toml") },
		"a custom endpoint": func(t *testing.T, f *fixture) {
			f.config(t, `openai_base_url = "http://127.0.0.1:1234/v1"`, "codex-home", "config.toml")
		},
		"a project with a model provider": func(t *testing.T, f *fixture) {
			f.config(t, local, "home", "work", "project", ".codex", "config.toml")
		},
		"a parent folder with a model provider": func(t *testing.T, f *fixture) {
			f.config(t, local, "home", "work", ".codex", "config.toml")
		},
		"a run in the home directory": func(t *testing.T, f *fixture) {
			f.config(t, local, "home", ".codex", "config.toml")
			f.workDir = filepath.Join(f.root, "home")
		},
		"a home directory that is a repository": func(t *testing.T, f *fixture) {
			f.config(t, local, "home", ".codex", "config.toml")
			f.config(t, "", "home", ".git", "HEAD")
		},
		"an API key in the instance's environment": func(_ *testing.T, f *fixture) {
			f.inst.Env = map[string]string{"CODEX_API_KEY": "k"}
		},
		"an API key in the process environment": func(t *testing.T, _ *fixture) { t.Setenv("CODEX_API_KEY", "k") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			setup(t, f)
			if got, err := f.knownModels(); got != nil || err != nil {
				t.Fatalf("models = %+v, %v, want no claim", got, err)
			}
		})
	}
}

func TestKnownModelsSaysWhyItCouldNotTell(t *testing.T) {
	const noCatalog = "catalog not available"
	for _, tc := range []struct {
		name  string
		want  string
		setup func(t *testing.T, f *fixture)
	}{
		{"a login that cannot be read", "login status not available", func(_ *testing.T, f *fixture) { delete(f.probes, "login status") }},
		{"no catalog", noCatalog, func(_ *testing.T, f *fixture) { delete(f.probes, "debug models") }},
		{"an unparseable catalog", noCatalog, func(_ *testing.T, f *fixture) { f.probes["debug models"] = "not json" }},
		{"an empty catalog", noCatalog, func(t *testing.T, f *fixture) {
			f.probes["debug models"] = `{"models":[]}`
			f.fetched(t, 0)
		}},
		// Codex prints its bundled list, successfully, when it cannot fetch one.
		{"a catalog that was never fetched", noCatalog, func(t *testing.T, f *fixture) {
			if err := os.Remove(filepath.Join(f.inst.ConfigDir, modelsCacheFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{"a catalog that could not be refreshed", noCatalog, func(t *testing.T, f *fixture) { f.fetched(t, liveCatalogAge+time.Second) }},
		{"a bundled list instead of another account's cache", noCatalog, func(_ *testing.T, f *fixture) {
			f.probes["debug models"] = `{"models":[{"slug":"gpt-7-sol"}]}`
		}},
		{"a broken configuration", "configuration not readable", func(t *testing.T, f *fixture) {
			f.config(t, `model_provider = `, "codex-home", "config.toml")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(t, f)
			if got, err := f.knownModels(); got != nil || err == nil || err.Error() != tc.want {
				t.Fatalf("models = %+v, %v, want the reason %q", got, err, tc.want)
			}
		})
	}
}

// TestKnownModelsChecksDespiteUnrelatedConfiguration: neither a project setting
// of another kind nor the default Codex home of an instance with its own says
// anything about the endpoint.
func TestKnownModelsChecksDespiteUnrelatedConfiguration(t *testing.T) {
	f := newFixture(t)
	f.config(t, `sandbox_mode = "read-only"`, "home", "work", "project", ".codex", "config.toml")
	f.config(t, `model_provider = "local"`, "home", ".codex", "config.toml")
	if got, err := f.knownModels(); err != nil || len(got) == 0 {
		t.Fatalf("models = %+v, %v, want the catalog", got, err)
	}
}

func TestSystemConfigDir(t *testing.T) {
	for _, tc := range []struct{ goos, programData, want string }{
		{"darwin", "", "/etc/codex"},
		{"linux", "", "/etc/codex"},
		{"windows", "data", filepath.Join("data", "OpenAI", "Codex")},
		{"windows", "", filepath.Join(`C:\ProgramData`, "OpenAI", "Codex")},
	} {
		if got := systemConfigDir(tc.goos, tc.programData); got != tc.want {
			t.Errorf("systemConfigDir(%q, %q) = %q, want %q", tc.goos, tc.programData, got, tc.want)
		}
	}
}
