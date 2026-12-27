package provider

import "context"

// KnownModel is one model a harness is certain to accept.
type KnownModel struct {
	ID string
	// Hidden marks a model that is accepted but not worth suggesting, such as
	// one the harness keeps for its own use or no longer offers.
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
	// KnownModels returns every model the instance accepts, the provider's own
	// preferred order first. It reports false whenever the list is not a live,
	// complete answer. It must never consume model usage.
	KnownModels(ctx context.Context, inst Instance, h Host) ([]KnownModel, bool)
}

// KnownModels returns every model the instance accepts, or false when that
// cannot be said for certain and a name must be taken as it is.
func (c *Checker) KnownModels(ctx context.Context, inst Instance) ([]KnownModel, bool) {
	ad, err := c.Registry.Lookup(inst.Kind)
	if err != nil {
		return nil, false
	}
	verifier, ok := ad.(ModelVerifier)
	if !ok {
		return nil, false
	}
	host, err := c.host(inst)
	if err != nil {
		return nil, false
	}
	return verifier.KnownModels(ctx, inst, host)
}
