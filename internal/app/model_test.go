package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/task"
)

// catalogAdapter answers with an authoritative catalog per instance id; an
// instance without one cannot be checked.
type catalogAdapter struct {
	stubAdapter
	catalogs map[string][]provider.KnownModel
	unready  string
}

func (a catalogAdapter) KnownModels(_ context.Context, inst provider.Instance, _ provider.Host, _ string) ([]provider.KnownModel, error) {
	if inst.ID == "unreadable" {
		return nil, errors.New("catalog not available")
	}
	return a.catalogs[inst.ID], nil
}

func (a catalogAdapter) CheckHealth(_ context.Context, inst provider.Instance, _ provider.Host) provider.Health {
	if inst.ID == a.unready {
		return provider.Health{State: provider.HealthNotAuthenticated}
	}
	return provider.Health{State: provider.HealthReady}
}

func known(ids ...string) []provider.KnownModel {
	var out []provider.KnownModel
	for _, id := range ids {
		out = append(out, provider.KnownModel{ID: id})
	}
	return out
}

func TestEnsureModelKnown(t *testing.T) {
	instance := func(id string, kind provider.Kind, enabled bool) provider.Instance {
		return provider.Instance{ID: id, Kind: kind, Enabled: enabled}
	}
	set, err := provider.NewSet("codex", []provider.Instance{
		instance("codex", provider.KindCodex, true),
		instance("newer", provider.KindCodex, true),
		instance("unreadable", provider.KindCodex, true),
		instance("loggedout", provider.KindCodex, true),
		instance("off", provider.KindCodex, false),
		instance("claude", provider.KindClaudeCode, true),
	})
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	pool := func(id string, members ...string) provider.Pool {
		p := provider.Pool{ID: id}
		for _, m := range members {
			p.Members = append(p.Members, provider.PoolMember{ProviderID: m})
		}
		return p
	}
	set = set.WithPools([]provider.Pool{
		pool("both", "codex", "newer"),
		pool("partly", "codex", "unreadable"),
		pool("one-ready", "codex", "loggedout", "off"),
		pool("partly-first", "unreadable", "codex"),
		pool("mixed", "codex", "claude"),
		pool("none-ready", "loggedout", "off"),
	})
	ch := provider.NewChecker(provider.NewRegistry(
		catalogAdapter{
			stubAdapter: stubAdapter{kind: provider.KindCodex},
			unready:     "loggedout",
			catalogs: map[string][]provider.KnownModel{
				"codex": append([]provider.KnownModel{{ID: "gpt-6.2-sol", Aliases: []string{"sol", "gpt-sol"}}},
					append(known("gpt-6.1-sol", "gpt-6.2-astra"), provider.KnownModel{ID: "gpt-reserve", Hidden: true})...),
				"newer": known("gpt-7-sol"),
			},
		},
		stubAdapter{kind: provider.KindClaudeCode, health: provider.Health{State: provider.HealthReady}},
	))

	for _, tc := range []struct {
		name string
		task task.Task
		want string // the refusal's text, empty when the task is accepted
		note string // what an accepted task is noted for
	}{
		{name: "a known model", task: task.Task{Provider: "codex", Model: "gpt-6.1-sol"}},
		{name: "a family", task: task.Task{Provider: "codex", Model: "sol"}},
		{name: "a family in the long spelling", task: task.Task{Provider: "codex", Model: "GPT-Sol"}},
		{name: "a family on a pool", task: task.Task{Pool: "both", Model: "sol"}},
		{name: "a hidden model", task: task.Task{Provider: "codex", Model: "gpt-reserve"}},
		{name: "no model", task: task.Task{Provider: "codex"}},
		{name: "a script job", task: task.Task{Kind: task.KindScript, Model: "gpt-nope"}},
		{name: "a harness without a catalog", task: task.Task{Provider: "claude", Model: "claude-opus-5[1m]"}},
		{name: "an unreadable catalog", task: task.Task{Provider: "unreadable", Model: "gpt-nope"},
			note: `model "gpt-nope" could not be checked on provider "unreadable" (catalog not available)`},
		{name: "a provider that is not configured", task: task.Task{Provider: "nope", Model: "gpt-nope"}},
		{name: "an unknown model", task: task.Task{Provider: "codex", Model: "gpt-nope"},
			want: `model "gpt-nope" is not available on provider "codex"; valid models, closest match first: gpt-6.2-sol, gpt-6.1-sol, gpt-6.2-astra (an empty model uses the provider's default)`},
		{name: "the default provider", task: task.Task{Model: "gpt-nope"}, want: `provider "codex"`},
		{name: "a pool where one member accepts it", task: task.Task{Pool: "both", Model: "gpt-7-sol"}},
		{name: "a pool where no member accepts it", task: task.Task{Pool: "both", Model: "gpt-nope"},
			want: `model "gpt-nope" is not available on pool "both"; valid models, closest match first: gpt-7-sol, gpt-6.2-sol, gpt-6.1-sol, gpt-6.2-astra`},
		{name: "a pool with a member that cannot be checked", task: task.Task{Pool: "partly", Model: "gpt-nope"},
			note: `model "gpt-nope" could not be checked on provider "unreadable" (catalog not available)`},
		{name: "a pool where a later member accepts it", task: task.Task{Pool: "partly-first", Model: "gpt-6.1-sol"}},
		{name: "a pool of Codex and Claude", task: task.Task{Pool: "mixed", Model: "opus"}},
		{name: "a pool whose other members cannot run", task: task.Task{Pool: "one-ready", Model: "gpt-nope"}, want: `pool "one-ready"`},
		{name: "a pool without a member that can run", task: task.Task{Pool: "none-ready", Model: "gpt-nope"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note, err := EnsureModelKnown(context.Background(), set, ch, tc.task)
			if note != tc.note {
				t.Fatalf("note = %q, want %q", note, tc.note)
			}
			if tc.want == "" {
				if err != nil {
					t.Fatalf("err = %v, want the task accepted", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to say %q", err, tc.want)
			}
		})
	}
}

func TestClosestFirst(t *testing.T) {
	catalog := []string{"gpt-6.3-astra", "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-6-sol"}
	for _, tc := range []struct {
		name string
		want []string // the leading entries
	}{
		{"sol", []string{"gpt-6.2-sol", "gpt-6.1-sol", "gpt-6-sol"}},
		{"GPT-Sol", []string{"gpt-6.2-sol", "gpt-6.1-sol", "gpt-6-sol"}},
		{"gpt-6.1", []string{"gpt-6.1-terra", "gpt-6.1-sol"}},
		{"gpt-6.1-soll", []string{"gpt-6.1-sol"}},
		{"-", []string{}},
	} {
		got := closestFirst(tc.name, catalog)
		if len(got) != len(catalog) || !slices.Equal(got[:len(tc.want)], tc.want) {
			t.Errorf("closestFirst(%q) = %v, want it to start with %v", tc.name, got, tc.want)
		}
	}
}

// deadlineAdapter records the deadline each check was given.
type deadlineAdapter struct {
	stubAdapter
	seen *[]time.Time
}

func (a deadlineAdapter) KnownModels(ctx context.Context, _ provider.Instance, _ provider.Host, _ string) ([]provider.KnownModel, error) {
	deadline, _ := ctx.Deadline()
	*a.seen = append(*a.seen, deadline)
	return known("m"), nil
}

// TestEnsureModelKnownSharesOneDeadline: a hanging CLI must not hold up a save
// once per pool member.
func TestEnsureModelKnownSharesOneDeadline(t *testing.T) {
	set, err := provider.NewSet("a", []provider.Instance{
		{ID: "a", Kind: provider.KindCodex, Enabled: true}, {ID: "b", Kind: provider.KindCodex, Enabled: true},
	})
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	set = set.WithPools([]provider.Pool{{ID: "p", Members: []provider.PoolMember{{ProviderID: "a"}, {ProviderID: "b"}}}})
	var seen []time.Time
	ch := provider.NewChecker(provider.NewRegistry(deadlineAdapter{stubAdapter{kind: provider.KindCodex}, &seen}))

	latest := time.Now().Add(provider.CheckTimeout + time.Minute)
	if _, err := EnsureModelKnown(context.Background(), set, ch, task.Task{Pool: "p", Model: "x"}); err == nil {
		t.Fatal("want the model refused")
	}
	if len(seen) != 2 || seen[0].IsZero() || !seen[0].Equal(seen[1]) || seen[0].After(latest) {
		t.Fatalf("deadlines = %v, want one shared by both members", seen)
	}
}

// hangingAdapter answers only when it is no longer waited for.
type hangingAdapter struct{ stubAdapter }

func (hangingAdapter) KnownModels(ctx context.Context, _ provider.Instance, _ provider.Host, _ string) ([]provider.KnownModel, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestEnsureModelKnownAcceptsWhenTheDeadlineExpires(t *testing.T) {
	set, err := provider.NewSet("a", []provider.Instance{{ID: "a", Kind: provider.KindCodex, Enabled: true}})
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	set = set.WithPools([]provider.Pool{{ID: "p", Members: []provider.PoolMember{{ProviderID: "a"}}}})
	ch := provider.NewChecker(provider.NewRegistry(hangingAdapter{stubAdapter{kind: provider.KindCodex}}))
	expired, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	for _, tk := range []task.Task{{Provider: "a", Model: "sol"}, {Pool: "p", Model: "sol"}} {
		note, err := EnsureModelKnown(expired, set, ch, tk)
		if err != nil || !strings.Contains(note, "could not be checked") {
			t.Fatalf("note = %q, err = %v, want the task accepted with a note", note, err)
		}
	}
}
