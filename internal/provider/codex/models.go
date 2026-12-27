package codex

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/danielmaier42/claudeq/internal/provider"
)

// endpointEnv are the variables that send a run to an account or an endpoint
// other than the ChatGPT login the catalog describes.
var endpointEnv = []string{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL"}

// KnownModels implements provider.ModelVerifier. The answer is authoritative
// only for a ChatGPT login on OpenAI's own endpoint: that service refuses every
// model outside its catalog. An API key reaches models Codex does not list, and
// a custom model provider has names of its own, so neither can be checked.
//
// Two catalogs are read, both from the CLI and never from a cache here, because
// updating Codex in place changes them under a running daemon. The refreshed one
// holds what the account is offered, including models newer than the binary; the
// bundled one adds models the account no longer lists. A name in either is
// accepted. Without both, nothing is claimed.
func (a *Adapter) KnownModels(ctx context.Context, inst provider.Instance, h provider.Host) ([]provider.KnownModel, bool) {
	bin := a.ResolveBinary(inst)
	if bin == "" || !usesOpenAIEndpoint(ctx, inst, h) {
		return nil, false
	}
	status, err := h.Probe(ctx, a.probeCommand(inst, bin, "login", "status"))
	if err != nil || !strings.Contains(strings.ToLower(string(status)), "using chatgpt") {
		return nil, false
	}
	offered, ok := a.readCatalog(ctx, inst, h, bin)
	if !ok {
		return nil, false
	}
	bundled, ok := a.readCatalog(ctx, inst, h, bin, "--bundled")
	if !ok {
		return nil, false
	}
	seen := make(map[string]bool, len(offered))
	for _, m := range offered {
		seen[m.ID] = true
	}
	for _, m := range bundled {
		if !seen[m.ID] {
			offered = append(offered, provider.KnownModel{ID: m.ID, Hidden: true})
		}
	}
	return offered, true
}

// readCatalog asks the CLI for one of its catalogs.
func (a *Adapter) readCatalog(ctx context.Context, inst provider.Instance, h provider.Host, bin string, flags ...string) ([]provider.KnownModel, bool) {
	out, err := h.Probe(ctx, a.probeCommand(inst, bin, append([]string{"debug", "models"}, flags...)...))
	if err != nil {
		return nil, false
	}
	var cat modelCatalog
	if err := decodeJSON(out, &cat); err != nil {
		return nil, false
	}
	var models []provider.KnownModel
	for _, m := range cat.Models {
		if m.Slug != "" {
			models = append(models, provider.KnownModel{ID: m.Slug, Hidden: m.Visibility == "hide"})
		}
	}
	return models, len(models) > 0
}

// usesOpenAIEndpoint reports whether the instance's runs are known to go to
// OpenAI's own service. A configuration that cannot be read counts as a no.
func usesOpenAIEndpoint(ctx context.Context, inst provider.Instance, h provider.Host) bool {
	for _, name := range endpointEnv {
		if inst.Env[name] != "" || (inst.Execution.IsNative() && os.Getenv(name) != "") {
			return false
		}
	}
	data, err := readConfigFile(ctx, h, inst)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	var cfg struct {
		ModelProvider    string `toml:"model_provider"`
		Profile          string `toml:"profile"`
		OpenAIBaseURL    string `toml:"openai_base_url"`
		ChatGPTBaseURL   string `toml:"chatgpt_base_url"`
		ModelCatalogJSON string `toml:"model_catalog_json"`
	}
	if err := toml.Unmarshal(data, &cfg); err != nil {
		return false
	}
	// A profile can set any of the other keys.
	return (cfg.ModelProvider == "" || cfg.ModelProvider == "openai") &&
		cfg.Profile == "" && cfg.OpenAIBaseURL == "" && cfg.ChatGPTBaseURL == "" && cfg.ModelCatalogJSON == ""
}
