package app

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/danielmaier42/claudeq/internal/provider"
	"github.com/danielmaier42/claudeq/internal/task"
)

// EnsureModelKnown refuses a task whose model its provider is certain not to
// accept, naming the valid ones so the caller can correct itself. Such a job
// would only fail seconds after it starts. An alias of a valid model is accepted
// and stored as it is; a run resolves it when it starts.
//
// Whatever cannot be checked is accepted: a harness without an authoritative
// catalog (see provider.ModelVerifier), a catalog that could not be read, an
// empty model (the provider's default), and a script job, which has no model. So
// is a model whose check takes longer than provider.CheckTimeout in all.
//
// A pool runs the task on whichever member is free, so its model is refused only
// when every member that can run was checked and none accepts it.
//
// unchecked is a note for the caller when the task is accepted only because a
// check that should have worked did not.
func EnsureModelKnown(ctx context.Context, set provider.Set, ch *provider.Checker, t task.Task) (unchecked string, err error) {
	if t.Model == "" || t.IsScript() {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, provider.CheckTimeout)
	defer cancel()
	target, members := modelTarget(set, t)
	var valid []string
	for _, inst := range members {
		models, err := ch.KnownModels(ctx, inst, t.WorkingDir)
		if len(models) == 0 {
			if t.Pool != "" && ctx.Err() == nil && ch.Check(ctx, inst).KnownUnready() {
				continue // the pool passes it over, so it has no say
			}
			if err == nil {
				return "", nil
			}
			unchecked = fmt.Sprintf("model %q could not be checked on provider %q (%v)", t.Model, inst.ID, err)
			continue
		}
		if _, ok := provider.FindModel(models, t.Model); ok {
			return "", nil
		}
		for _, m := range models {
			if !m.Hidden && !slices.Contains(valid, m.ID) {
				valid = append(valid, m.ID)
			}
		}
	}
	if unchecked != "" || len(valid) == 0 {
		return unchecked, nil
	}
	return "", fmt.Errorf("model %q is not available on %s; valid models, closest match first: %s (an empty model uses the provider's default)",
		t.Model, target, strings.Join(closestFirst(t.Model, valid), ", "))
}

// ModelChoiceChanged reports whether an edit chose another model, or something
// else to run it on. Only then is the model checked again, so a task whose model
// has since gone can still have its prompt or schedule edited.
func ModelChoiceChanged(before, after task.Task) bool {
	return before.Model != after.Model || before.Provider != after.Provider || before.Pool != after.Pool
}

// modelTarget names what the task runs on and lists the instances that may take
// it. A provider that is not configured yields none: whether a task's provider
// exists and can run is EnsureTaskTarget's question.
func modelTarget(set provider.Set, t task.Task) (string, []provider.Instance) {
	if t.Pool != "" {
		p, _ := set.LookupPool(t.Pool)
		var members []provider.Instance
		for _, inst := range set.PoolMembers(p) {
			if inst.Enabled {
				members = append(members, inst)
			}
		}
		return fmt.Sprintf("pool %q", t.Pool), members
	}
	id := t.Provider
	if id == "" {
		id = set.DefaultID()
	}
	inst, ok := set.Lookup(id)
	if !ok {
		return "", nil
	}
	return fmt.Sprintf("provider %q", id), []provider.Instance{inst}
}

// closestFirst orders ids by how well they match name. Ids containing every part
// of name come first, so "sol" and "gpt-sol" lead to the gpt-*-sol models; the
// rest follow by edit distance, which catches typos. Ties keep the catalog's
// order, which lists newer models first.
func closestFirst(name string, ids []string) []string {
	name = strings.ToLower(name)
	parts := strings.FieldsFunc(name, func(r rune) bool { return strings.ContainsRune("-_/: ", r) })
	score := make(map[string]int, len(ids))
	for _, id := range ids {
		lower := strings.ToLower(id)
		missing := func(part string) bool { return !strings.Contains(lower, part) }
		if len(parts) == 0 || slices.ContainsFunc(parts, missing) {
			score[id] = 1 + editDistance(name, lower)
		}
	}
	sorted := slices.Clone(ids)
	slices.SortStableFunc(sorted, func(a, b string) int { return score[a] - score[b] })
	return sorted
}

// editDistance is the Levenshtein distance between a and b in bytes.
func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := range len(a) {
		diagonal := row[0]
		row[0] = i + 1
		for j := range len(b) {
			substitute := diagonal
			if a[i] != b[j] {
				substitute++
			}
			diagonal = row[j+1]
			row[j+1] = min(substitute, row[j]+1, diagonal+1)
		}
	}
	return row[len(b)]
}
