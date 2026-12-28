package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/danielmaier42/claudeq/internal/provider"
)

// CheckHealth implements provider.Adapter. It costs no model usage: the binary,
// `codex --version`, then `codex login status`.
//
// It deliberately never runs `codex exec` to find out. The spike measured what
// that does without credentials: five WebSocket attempts, a fallback to HTTPS
// and five more — a readiness check that takes half a minute and looks like an
// outage.
func (a *Adapter) CheckHealth(ctx context.Context, inst provider.Instance, h provider.Host) provider.Health {
	if bad, ok := provider.CheckConfigDir(ctx, h, inst); !ok {
		return bad
	}

	bin := a.ResolveBinary(inst)
	if bin == "" {
		return provider.Health{
			State: provider.HealthNotInstalled,
			Reason: "Codex was not found. Install the CLI, or set its path in " +
				"Settings → Providers.",
		}
	}
	if err := executableFile(ctx, h, bin); err != nil {
		return provider.Health{
			State:  provider.HealthNotInstalled,
			Binary: bin,
			Reason: fmt.Sprintf("Codex at %s cannot be run: %s.", bin, err),
		}
	}

	// The binary is there and executable, so a probe that does not come back is
	// a failed check, not a missing install: CLI start-up misses the deadline on
	// a busy machine. Reporting that as "not installed" would be a verdict —
	// KnownUnready, so follow-up tasks are not even filed for the provider —
	// where dispatchq in fact knows nothing yet.
	version, err := h.Probe(ctx, a.probeCommand(inst, bin, "--version"))
	if err != nil {
		return provider.Health{
			State:  provider.HealthCheckFailed,
			Binary: bin,
			Reason: fmt.Sprintf("Codex at %s did not answer --version (%s).", bin, redact(err.Error())),
		}
	}

	// `codex login status` says it in the exit status and writes the words to
	// stderr either way: "Logged in using ChatGPT" or "Not logged in".
	out, loginErr := h.Probe(ctx, a.probeCommand(inst, bin, "login", "status"))
	detail := firstLine(string(version))
	if loginErr != nil {
		// A non-zero exit means "not logged in" only when the CLI said so. A
		// probe that timed out or died says nothing about the account, and
		// reporting it as logged out would refuse new tasks for a provider that
		// may be perfectly fine.
		if !saysNotLoggedIn(string(out)) {
			return provider.Health{
				State:  provider.HealthCheckFailed,
				Binary: bin,
				Detail: detail,
				Reason: fmt.Sprintf("Codex at %s could not report its login status (%s).", bin, redact(loginErr.Error())),
			}
		}
		return provider.Health{
			State:  provider.HealthNotAuthenticated,
			Binary: bin,
			Detail: detail,
			Reason: "Codex is not logged in. Run `codex login` in a terminal.",
		}
	}
	if status := firstLine(string(out)); status != "" {
		detail = strings.TrimSpace(detail + " · " + status)
	}
	return provider.Health{State: provider.HealthReady, Binary: bin, Detail: detail}
}

// builtinModels is the last resort when the CLI cannot name any model: the
// newest release of each family in the catalog of Codex 0.179. It is suggested
// and gives an alias a meaning, but it never refuses a model.
var builtinModels = []catalogModel{
	{Slug: "gpt-6.3-astra", DisplayName: "GPT-6.3 Astra"},
	{Slug: "gpt-6.2-sol", DisplayName: "GPT-6.2 Sol"},
	{Slug: "gpt-6.1-terra", DisplayName: "GPT-6.1 Terra"},
	{Slug: "gpt-6-luna", DisplayName: "GPT-6 Luna"},
}

// modelCatalog is what `codex debug models` answers with.
type modelCatalog struct {
	Models []catalogModel `json:"models"`
}

type catalogModel struct {
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	Visibility  string `json:"visibility"`
}

// ListModels implements provider.Adapter: what the instance's account offers,
// led by the aliases ResolveModel understands. An instance whose models cannot
// be known (see KnownModels) is offered the ones the CLI bundles, without
// aliases, because none is resolved there.
func (a *Adapter) ListModels(ctx context.Context, inst provider.Instance, h provider.Host) []provider.Model {
	ctx, cancel := context.WithTimeout(ctx, provider.CheckTimeout)
	defer cancel()
	models, _ := a.aliasCatalog(ctx, inst, h, "")
	if len(models) == 0 {
		return menu(a.bundled(ctx, inst, h), false)
	}
	return menu(models, true)
}

// bundled is the catalog that comes with the instance's CLI, or the built-in one
// when the CLI cannot be asked.
func (a *Adapter) bundled(ctx context.Context, inst provider.Instance, h provider.Host) []provider.KnownModel {
	if bin := a.ResolveBinary(inst); bin != "" {
		var cat modelCatalog
		out, err := h.Probe(ctx, a.probeCommand(inst, bin, "debug", "models", "--bundled"))
		if err == nil && decodeJSON(out, &cat) == nil {
			if models := known(cat.Models); len(models) > 0 {
				return models
			}
		}
	}
	return known(builtinModels)
}

// menu turns a catalog into the list the app offers: no hidden models, and with
// aliases one "latest" entry per family in front.
func menu(catalog []provider.KnownModel, aliases bool) []provider.Model {
	var latest, models []provider.Model
	for _, m := range catalog {
		if m.Hidden {
			continue
		}
		if aliases && len(m.Aliases) > 0 {
			family := m.Aliases[0]
			latest = append(latest, provider.Model{ID: family, Label: strings.ToUpper(family[:1]) + family[1:] + " (latest)"})
		}
		models = append(models, provider.Model{ID: m.ID, Label: m.Label})
	}
	return append(latest, models...)
}

// saysNotLoggedIn reports whether the CLI itself said nobody is signed in, as
// opposed to the probe failing for reasons of its own.
func saysNotLoggedIn(out string) bool {
	return strings.Contains(strings.ToLower(out), "not logged in")
}

// probeCommand builds a readiness probe for this instance — same binary, same
// account directory as a run, so the answer is about the account the jobs would
// actually use.
func (a *Adapter) probeCommand(inst provider.Instance, bin string, args ...string) provider.Command {
	return provider.Command{Path: bin, Args: args, Env: a.env(inst)}
}

// executableFile reports why a path cannot be run, or nil when it can. The
// instance's host applies the rule of its platform; only the reason is
// redacted here.
func executableFile(ctx context.Context, h provider.Host, p string) error {
	if err := h.Executable(ctx, p); err != nil {
		return fmt.Errorf("%s", redact(err.Error()))
	}
	return nil
}

// decodeJSON reads the first JSON value out of a CLI's combined output, which
// can be preceded by a notice and followed by a warning.
func decodeJSON(out []byte, into any) error {
	if i := strings.IndexByte(string(out), '{'); i > 0 {
		out = out[i:]
	}
	return json.NewDecoder(strings.NewReader(string(out))).Decode(into)
}

// firstLine is the first non-empty line of s, for the short detail shown on the
// provider card.
func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if t := strings.TrimSpace(line); t != "" {
			return t
		}
	}
	return ""
}

// redact keeps a probe's own words out of a reason that is logged and served
// over the API: the first line only, cut short.
func redact(s string) string {
	line := firstLine(s)
	const limit = 160
	if r := []rune(line); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return line
}
