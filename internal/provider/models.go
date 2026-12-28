package provider

import "context"

// KnownModel is one model of a harness's authoritative catalog.
type KnownModel struct {
	ID string
	// Hidden marks a model the harness accepts but does not offer in its own
	// model picker, so it is not suggested here either.
	Hidden bool
}

// ModelVerifier is implemented by an adapter whose CLI can name every model it
// accepts. It is separate from Adapter.ListModels, which only suggests: an
// adapter without it has its model names passed on unchecked.
//
// Claude Code does not implement it, because its help text names a few aliases
// as examples while the CLI also takes full names and suffixed variants.
// opencode does not either: a project's own opencode.json can add models that
// `opencode models` does not list from anywhere else.
type ModelVerifier interface {
	// KnownModels returns every model the instance accepts for a run in workDir
	// (as the task stores it), in the harness's own order. No models and no error
	// means the instance is one whose models cannot be known, such as an account
	// with an endpoint of its own. An error says why a list that should be there
	// could not be read live and complete. It must never consume model usage.
	KnownModels(ctx context.Context, inst Instance, h Host, workDir string) ([]KnownModel, error)
}

// KnownModels asks the instance's adapter for its models (see
// ModelVerifier.KnownModels). An adapter that cannot tell claims none.
func (c *Checker) KnownModels(ctx context.Context, inst Instance, workDir string) ([]KnownModel, error) {
	ad, err := c.Registry.Lookup(inst.Kind)
	if err != nil {
		return nil, err
	}
	verifier, ok := ad.(ModelVerifier)
	if !ok {
		return nil, nil
	}
	host, err := c.host(inst)
	if err != nil {
		return nil, err
	}
	return verifier.KnownModels(ctx, inst, host, workDir)
}
