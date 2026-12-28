package codex

import (
	"cmp"
	"context"
	"errors"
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
	versionedRe = regexp.MustCompile(`^gpt-\d\S*$`)
)

// ResolveModel implements provider.ModelResolver. Codex knows full model ids
// only, so "sol" and "gpt-sol" are turned into the newest gpt-<version>-sol of
// the account's catalog.
//
// That holds only where KnownModels can tell which models there are. Any other
// endpoint has names of its own, and one called "sol" or "mistral" there is
// passed on exactly as given. So is a name that matches nothing in a list that
// is not the live one, because only the live one can refuse.
func (a *Adapter) ResolveModel(ctx context.Context, inst provider.Instance, h provider.Host, workDir, model string) (string, error) {
	if model == "" || versionedRe.MatchString(model) {
		return model, nil
	}
	catalog, live := a.aliasCatalog(ctx, inst, h, workDir)
	if m, ok := provider.FindModel(catalog, model); ok {
		return m.ID, nil
	}
	if live {
		return "", fmt.Errorf("model %q is not available on provider %q: its catalog has no model and no family of that name",
			model, inst.Label())
	}
	return model, nil
}

// aliasCatalog returns the models an alias is resolved against for a run in
// workDir, and whether they are the account's live catalog. When that should be
// there but cannot be read, the last one Codex knows or the one it bundles
// stands in. None are returned for an endpoint the catalog does not describe,
// or whose configuration cannot be read.
//
// An unreadable configuration may name another endpoint, where "sol" can be a
// model of its own. An unreadable login status leaves no such doubt: the run is
// known to go to OpenAI, which has no model called "sol", so the alias is
// resolved even though the kind of login is not known.
func (a *Adapter) aliasCatalog(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) (models []provider.KnownModel, live bool) {
	models, err := a.accountCatalog(ctx, inst, h, workDir)
	switch {
	case err == nil:
		return models, len(models) > 0
	case !errors.Is(err, errNoCatalog) && !errors.Is(err, errNoLogin):
		return nil, false
	case len(models) == 0:
		models = a.bundled(ctx, inst, h)
	}
	return models, false
}

// known converts a catalog and gives the newest release of each family the
// family's name as an alias, in both spellings. A hidden release never gets one:
// Codex does not offer it, so the account may refuse it.
func known(catalog []catalogModel) []provider.KnownModel {
	var models []provider.KnownModel
	newest := map[string]int{} // family to index in models
	for _, c := range catalog {
		if c.Slug == "" {
			continue
		}
		m := provider.KnownModel{ID: c.Slug, Label: cmp.Or(c.DisplayName, c.Slug), Hidden: c.Visibility == "hide"}
		models = append(models, m)
		family, version := release(m.ID)
		if m.Hidden || family == "" {
			continue
		}
		if at, seen := newest[family]; seen {
			if _, other := release(models[at].ID); slices.Compare(version, other) <= 0 {
				continue
			}
		}
		newest[family] = len(models) - 1
	}
	for family, at := range newest {
		models[at].Aliases = []string{family, "gpt-" + family}
	}
	return models
}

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
