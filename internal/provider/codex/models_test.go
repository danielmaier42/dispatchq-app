package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/provider"
)

// modelProber answers by the whole argument list, because the two catalogs
// differ only in a flag.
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

// liveInstance is an instance whose Codex fetched the catalog age ago.
func liveInstance(t *testing.T, catalog string, age time.Duration) provider.Instance {
	t.Helper()
	for _, name := range endpointEnv {
		t.Setenv(name, "")
	}
	inst := isolated(t, fakeBinary(t))
	cache := fmt.Sprintf(`{"fetched_at":%q,%s`, time.Now().Add(-age).UTC().Format(time.RFC3339Nano), strings.TrimPrefix(catalog, "{"))
	writeFile(t, filepath.Join(inst.ConfigDir, modelsCacheFile), cache)
	return inst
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
	p := signedIn()
	inst := liveInstance(t, p["debug models"], time.Minute)
	got, ok := newAdapter("").KnownModels(context.Background(), inst, provider.NativeHost{Prober: p}, t.TempDir())
	want := []provider.KnownModel{{ID: "gpt-7-sol"}, {ID: "gpt-reserve", Hidden: true}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %+v, %t, want %+v", got, ok, want)
	}
}

// TestKnownModelsFollowsAnUpdatedCatalog: the suggestion list is remembered for
// the daemon's lifetime, but a stale list must never refuse a new model.
func TestKnownModelsFollowsAnUpdatedCatalog(t *testing.T) {
	a, p := newAdapter(""), signedIn()
	h := provider.NativeHost{Prober: p}
	inst := liveInstance(t, p["debug models"], time.Minute)
	a.ListModels(context.Background(), inst, h)
	a.KnownModels(context.Background(), inst, h, t.TempDir())

	p["debug models"] = `{"models":[{"slug":"gpt-8-sol"}]}`
	inst.ConfigDir = liveInstance(t, p["debug models"], 0).ConfigDir
	got, ok := a.KnownModels(context.Background(), inst, h, t.TempDir())
	if !ok || got[0].ID != "gpt-8-sol" {
		t.Fatalf("models = %+v, %t, want the updated catalog", got, ok)
	}
}

func TestKnownModelsClaimsNothingItCannotProve(t *testing.T) {
	const local = `model_provider = "local"`
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, p modelProber, inst *provider.Instance, workDir string)
	}{
		{"an API key login", func(_ *testing.T, p modelProber, _ *provider.Instance, _ string) {
			p["login status"] = "Logged in using an API key - sk-***"
		}},
		{"a login that cannot be read", func(_ *testing.T, p modelProber, _ *provider.Instance, _ string) {
			delete(p, "login status")
		}},
		{"no catalog", func(_ *testing.T, p modelProber, _ *provider.Instance, _ string) {
			delete(p, "debug models")
		}},
		{"an unparseable catalog", func(_ *testing.T, p modelProber, _ *provider.Instance, _ string) {
			p["debug models"] = "not json"
		}},
		{"an empty catalog", func(t *testing.T, p modelProber, inst *provider.Instance, _ string) {
			p["debug models"] = `{"models":[]}`
			inst.ConfigDir = liveInstance(t, p["debug models"], 0).ConfigDir
		}},
		// Codex prints its bundled list, successfully, when it cannot fetch one.
		{"a catalog that was never fetched", func(t *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			if err := os.Remove(filepath.Join(inst.ConfigDir, modelsCacheFile)); err != nil {
				t.Fatal(err)
			}
		}},
		{"a catalog that could not be refreshed", func(t *testing.T, p modelProber, inst *provider.Instance, _ string) {
			inst.ConfigDir = liveInstance(t, p["debug models"], time.Hour).ConfigDir
		}},
		{"a bundled list instead of another account's cache", func(_ *testing.T, p modelProber, _ *provider.Instance, _ string) {
			p["debug models"] = `{"models":[{"slug":"gpt-7-sol"}]}`
		}},
		{"a custom model provider", func(t *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			writeFile(t, filepath.Join(inst.ConfigDir, "config.toml"), local)
		}},
		{"a profile", func(t *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			writeFile(t, filepath.Join(inst.ConfigDir, "config.toml"), `profile = "work"`)
		}},
		{"a custom endpoint", func(t *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			writeFile(t, filepath.Join(inst.ConfigDir, "config.toml"), `openai_base_url = "http://127.0.0.1:1234/v1"`)
		}},
		{"a broken configuration", func(t *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			writeFile(t, filepath.Join(inst.ConfigDir, "config.toml"), `model_provider = `)
		}},
		{"a project with a model provider", func(t *testing.T, _ modelProber, _ *provider.Instance, workDir string) {
			writeFile(t, filepath.Join(workDir, ".codex", "config.toml"), local)
		}},
		{"a parent folder with a profile", func(t *testing.T, _ modelProber, _ *provider.Instance, workDir string) {
			writeFile(t, filepath.Join(filepath.Dir(workDir), ".codex", "config.toml"), `profile = "work"`)
		}},
		{"an API key in the instance's environment", func(_ *testing.T, _ modelProber, inst *provider.Instance, _ string) {
			inst.Env = map[string]string{"CODEX_API_KEY": "k"}
		}},
		{"an API key in the process environment", func(t *testing.T, _ modelProber, _ *provider.Instance, _ string) {
			t.Setenv("CODEX_API_KEY", "k")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := signedIn()
			inst := liveInstance(t, p["debug models"], time.Minute)
			workDir := filepath.Join(t.TempDir(), "project")
			tc.setup(t, p, &inst, workDir)
			if got, ok := newAdapter("").KnownModels(context.Background(), inst, provider.NativeHost{Prober: p}, workDir); ok {
				t.Fatalf("models = %+v, want no claim", got)
			}
		})
	}
}

// TestKnownModelsAcceptsAHarmlessProjectConfiguration: a project that only sets
// something else is still checked.
func TestKnownModelsAcceptsAHarmlessProjectConfiguration(t *testing.T) {
	p := signedIn()
	inst, workDir := liveInstance(t, p["debug models"], time.Minute), t.TempDir()
	writeFile(t, filepath.Join(workDir, ".codex", "config.toml"), `sandbox_mode = "read-only"`)
	if _, ok := newAdapter("").KnownModels(context.Background(), inst, provider.NativeHost{Prober: p}, workDir); !ok {
		t.Fatal("want the catalog")
	}
}
