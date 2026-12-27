package codex

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/danielmaier42/claudeq/internal/provider"
)

var (
	// releaseRe splits a catalog slug into its version and its family:
	// gpt-6.2-sol is version 6.2 of the family sol.
	releaseRe = regexp.MustCompile(`^gpt-(\d+(?:\.\d+)*)-(.+)$`)
	// versionedRe matches a name that states its version. It names one model
	// and is never an alias, so it needs no look at the catalog.
	versionedRe = regexp.MustCompile(`^gpt-\d`)
	// bareAliasRe matches a name that can only be meant as an alias: a single
	// word, with or without the gpt- in front.
	bareAliasRe = regexp.MustCompile(`^(?:gpt-)?[a-z]+$`)
)

// ResolveModel implements provider.ModelResolver. Codex knows full model ids
// only and refuses a family name, so "sol" and "gpt-sol" are turned into the
// newest gpt-<version>-sol the instance's CLI knows. The CLI is asked every
// time an alias is resolved, so an update of Codex takes effect with the next
// run rather than with the next start of the daemon.
func (a *Adapter) ResolveModel(ctx context.Context, inst provider.Instance, h provider.Host, model string) (string, error) {
	if model == "" || versionedRe.MatchString(model) {
		return model, nil
	}
	id, ok := resolveAlias(model, a.catalog.Refresh(inst, a.discover(ctx, inst, h)))
	if !ok {
		return "", fmt.Errorf("no Codex model matches the alias %q on provider %q: its catalog has no gpt-<version>-%s",
			model, inst.Label(), aliasFamily(model))
	}
	return id, nil
}

// resolveAlias returns the model id a configured name stands for in catalog. An
// exact id wins, then the newest release of the family the name gives. A name
// that is neither is returned unchanged, because a catalog is a suggestion and
// may not list every model. Only a bare alias without a match is reported as
// not ok: Codex would refuse it.
func resolveAlias(name string, catalog []provider.Model) (id string, ok bool) {
	if slices.ContainsFunc(catalog, func(m provider.Model) bool { return m.ID == name }) {
		return name, true
	}
	family := aliasFamily(name)
	var newest []int
	for _, m := range catalog {
		f, version := release(m.ID)
		if f == family && slices.Compare(version, newest) > 0 {
			id, newest = m.ID, version
		}
	}
	if id != "" {
		return id, true
	}
	return name, !bareAliasRe.MatchString(normalized(name))
}

// aliasFamily is the family an alias names, in either spelling.
func aliasFamily(name string) string { return strings.TrimPrefix(normalized(name), "gpt-") }

func normalized(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// release splits a slug into its family and version, or returns "" for a slug
// that is not a versioned release of a family.
func release(slug string) (family string, version []int) {
	m := releaseRe.FindStringSubmatch(slug)
	if m == nil {
		return "", nil
	}
	for _, part := range strings.Split(m[1], ".") {
		n, err := strconv.Atoi(part)
		if err != nil {
			return "", nil
		}
		version = append(version, n)
	}
	return m[2], version
}

// withAliases puts one "latest" entry per family in front of the catalog, in
// the order the catalog introduces them.
func withAliases(catalog []provider.Model) []provider.Model {
	var out []provider.Model
	seen := map[string]bool{}
	for _, m := range catalog {
		family, _ := release(m.ID)
		if family == "" || seen[family] {
			continue
		}
		seen[family] = true
		out = append(out, provider.Model{ID: family, Label: strings.ToUpper(family[:1]) + family[1:] + " (latest)"})
	}
	return append(out, catalog...)
}
