package codex

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/danielmaier42/claudeq/internal/provider"
)

func models(ids ...string) []provider.Model {
	out := make([]provider.Model, 0, len(ids))
	for _, id := range ids {
		out = append(out, provider.Model{ID: id})
	}
	return out
}

func TestResolveAlias(t *testing.T) {
	catalog := models("gpt-6.3-astra", "gpt-6-sol", "gpt-6.2-sol", "gpt-6.10-sol", "gpt-5.6-sol", "gpt-6.1-terra",
		"gpt-7-sol-fast", "gpt-5.1-codex-max", "gpt-daybreak-blue-latest", "gpt-5.5", "codex-auto-review")
	hidden := []provider.Model{{ID: "gpt-7-sol", Hidden: true}}
	for _, tc := range []struct {
		why, name, want string
		catalog         []provider.Model
		refused         bool
	}{
		{name: "sol", want: "gpt-6.10-sol"},
		{name: "gpt-sol", want: "gpt-6.10-sol"},
		{name: "GPT-Sol", want: "gpt-6.10-sol"},
		{name: "GPT-6-SOL", want: "gpt-6-sol"},
		{name: "terra", want: "gpt-6.1-terra"},
		{name: "codex-max", want: "gpt-5.1-codex-max"},
		{why: "two digits", name: "sol", want: "gpt-10-sol", catalog: models("gpt-9.9.9-sol", "gpt-10-sol")},
		{why: "a third component", name: "sol", want: "gpt-6.2.1-sol", catalog: models("gpt-6.2-sol", "gpt-6.2.1-sol")},
		// An exact id wins over a family of the same name.
		{why: "exact id", name: "sol", want: "sol", catalog: models("gpt-6-sol", "sol")},
		{why: "exact id", name: "gpt-sol", want: "gpt-sol", catalog: models("gpt-6-sol", "gpt-sol")},
		{name: "gpt-5.6-sol", want: "gpt-5.6-sol"},
		{name: "gpt-daybreak-blue-latest", want: "gpt-daybreak-blue-latest"},
		// A name the catalog does not list but that is no bare alias may still
		// be a model.
		{name: "o3", want: "o3"},
		{name: "codex-mini-latest", want: "codex-mini-latest"},
		{name: "nova", refused: true},
		{name: "gpt-nova", refused: true},
		{name: "gpt", refused: true},
		{why: "family not in the catalog", name: "sol", catalog: models("gpt-6-astra"), refused: true},
		// A hidden release is no "latest", but its own id still names it.
		{why: "hidden release", name: "sol", want: "gpt-6-sol", catalog: append(models("gpt-6-sol"), hidden...)},
		{why: "hidden release", name: "gpt-7-sol", want: "gpt-7-sol", catalog: hidden},
		{why: "only hidden releases", name: "sol", catalog: hidden, refused: true},
	} {
		t.Run(strings.TrimSpace(tc.name+" "+tc.why), func(t *testing.T) {
			cat := tc.catalog
			if cat == nil {
				cat = catalog
			}
			got, ok := resolveAlias(tc.name, cat)
			if ok == tc.refused {
				t.Fatalf("resolveAlias = %q, %v, want refused = %v", got, ok, tc.refused)
			}
			if ok && got != tc.want {
				t.Fatalf("resolveAlias = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestResolveModelFollowsAnUpdatedCLI: the catalog is asked per run, so a cron
// task follows a release without a restart of the daemon, and one failed
// question does not send it back to an older list.
func TestResolveModelFollowsAnUpdatedCLI(t *testing.T) {
	a, inst := newAdapter(""), instance(fakeBinary(t))
	p := &fakeProber{out: map[string][]byte{"debug": []byte(`{"models":[{"slug":"gpt-6-sol"}]}`)}, err: map[string]error{}}
	resolve := func(want string) {
		t.Helper()
		got, err := a.ResolveModel(context.Background(), inst, provider.NativeHost{Prober: p}, "sol")
		if err != nil || got != want {
			t.Fatalf("ResolveModel = %q, %v, want %q", got, err, want)
		}
	}
	resolve("gpt-6-sol")
	p.out["debug"] = []byte(`{"models":[{"slug":"gpt-6-sol"},{"slug":"gpt-99-sol"}]}`)
	resolve("gpt-99-sol")
	p.err["debug"] = errors.New("timed out")
	resolve("gpt-99-sol")
}

// TestResolveModelWithoutACatalog: a CLI that was never read is answered from
// the built-in list, and an alias that list lacks is refused, not passed on.
func TestResolveModelWithoutACatalog(t *testing.T) {
	a, inst := newAdapter(""), instance(fakeBinary(t))
	h := provider.NativeHost{Prober: &fakeProber{err: map[string]error{"debug": errors.New("unknown command")}}}
	got, err := a.ResolveModel(context.Background(), inst, h, "gpt-sol")
	if err != nil || got != "gpt-6.2-sol" {
		t.Fatalf("ResolveModel = %q, %v, want the built-in release", got, err)
	}
	_, err = a.ResolveModel(context.Background(), inst, h, "nova")
	if err == nil || !strings.Contains(err.Error(), `"nova"`) || !strings.Contains(err.Error(), `"Codex"`) {
		t.Fatalf("err = %v, want it to name the alias and the provider", err)
	}
}

// TestResolveModelAsksNothingForAFullID: a run that names its model does not
// pay for a catalog question.
func TestResolveModelAsksNothingForAFullID(t *testing.T) {
	p := &fakeProber{}
	for _, model := range []string{"", "gpt-5.6-sol", "gpt-77-unheard-of", "gpt-6-sol "} {
		got, err := newAdapter("").ResolveModel(context.Background(), instance(fakeBinary(t)), provider.NativeHost{Prober: p}, model)
		if err != nil || got != strings.TrimSpace(model) {
			t.Errorf("ResolveModel(%q) = %q, %v, want it as given", model, got, err)
		}
	}
	if len(p.cmds) != 0 {
		t.Errorf("the CLI was asked: %+v", p.cmds)
	}
}
