package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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
		"login status":           "Logged in using ChatGPT\n",
		"debug models":           `{"models":[{"slug":"gpt-7-sol","visibility":"list"},{"slug":"gpt-reserve","visibility":"hide"}]}`,
		"debug models --bundled": `{"models":[{"slug":"gpt-7-sol","visibility":"list"},{"slug":"gpt-5.5","visibility":"list"}]}`,
	}
}

func clearEndpointEnv(t *testing.T) {
	t.Helper()
	for _, name := range endpointEnv {
		t.Setenv(name, "")
	}
}

func TestKnownModelsJoinsBothCatalogs(t *testing.T) {
	clearEndpointEnv(t)
	got, ok := newAdapter("").KnownModels(context.Background(), isolated(t, fakeBinary(t)), provider.NativeHost{Prober: signedIn()})
	want := []provider.KnownModel{{ID: "gpt-7-sol"}, {ID: "gpt-reserve", Hidden: true}, {ID: "gpt-5.5", Hidden: true}}
	if !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %+v, %t, want %+v", got, ok, want)
	}
}

// TestKnownModelsFollowsAnUpdatedCLI: the suggestion list is remembered for the
// daemon's lifetime, but a stale list must never refuse a new model.
func TestKnownModelsFollowsAnUpdatedCLI(t *testing.T) {
	clearEndpointEnv(t)
	a, inst, p := newAdapter(""), isolated(t, fakeBinary(t)), signedIn()
	h := provider.NativeHost{Prober: p}
	a.ListModels(context.Background(), inst, h)
	a.KnownModels(context.Background(), inst, h)
	p["debug models"] = `{"models":[{"slug":"gpt-8-sol"}]}`
	got, ok := a.KnownModels(context.Background(), inst, h)
	if !ok || got[0].ID != "gpt-8-sol" {
		t.Fatalf("models = %+v, %t, want the updated catalog", got, ok)
	}
}

func TestKnownModelsClaimsNothingItCannotProve(t *testing.T) {
	answer := func(args, out string) func(modelProber) {
		return func(p modelProber) { p[args] = out }
	}
	fails := func(args string) func(modelProber) {
		return func(p modelProber) { delete(p, args) }
	}
	for _, tc := range []struct {
		name   string
		change func(modelProber)
		config string
		env    map[string]string
	}{
		{name: "an API key login", change: answer("login status", "Logged in using an API key - sk-***")},
		{name: "a login that cannot be read", change: fails("login status")},
		{name: "no refreshed catalog", change: fails("debug models")},
		{name: "no bundled catalog", change: fails("debug models --bundled")},
		{name: "an empty catalog", change: answer("debug models", `{"models":[]}`)},
		{name: "an unparseable catalog", change: answer("debug models", "not json")},
		{name: "a custom model provider", config: `model_provider = "local"`},
		{name: "a profile", config: `profile = "work"`},
		{name: "a custom endpoint", config: `openai_base_url = "http://127.0.0.1:1234/v1"`},
		{name: "a broken configuration", config: `model_provider = `},
		{name: "an API key in the instance's environment", env: map[string]string{"CODEX_API_KEY": "k"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearEndpointEnv(t)
			p, inst := signedIn(), isolated(t, fakeBinary(t))
			inst.Env = tc.env
			if tc.change != nil {
				tc.change(p)
			}
			if err := os.WriteFile(filepath.Join(inst.ConfigDir, "config.toml"), []byte(tc.config), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			if got, ok := newAdapter("").KnownModels(context.Background(), inst, provider.NativeHost{Prober: p}); ok {
				t.Fatalf("models = %+v, want no claim", got)
			}
		})
	}
	t.Run("an API key in the process environment", func(t *testing.T) {
		clearEndpointEnv(t)
		t.Setenv("CODEX_API_KEY", "k")
		if _, ok := newAdapter("").KnownModels(context.Background(), isolated(t, fakeBinary(t)), provider.NativeHost{Prober: signedIn()}); ok {
			t.Fatal("want no claim")
		}
	})
}
