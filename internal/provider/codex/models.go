package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/danielmaier42/claudeq/internal/provider"
)

// endpointEnv are the variables that send a run to an account or an endpoint
// other than the ChatGPT login the catalog describes.
var endpointEnv = []string{"CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "OPENAI_BASE_URL"}

const (
	// modelsCacheFile is where Codex keeps the catalog it last fetched.
	modelsCacheFile = "models_cache.json"
	// modelsCacheLimit bounds that file; it holds every model's instructions.
	modelsCacheLimit = 16 << 20
	// liveCatalogAge is how old the fetched catalog may be right after Codex was
	// asked for it. Codex refreshes one older than five minutes, so anything
	// past this means the refresh failed.
	liveCatalogAge = 10 * time.Minute
)

// KnownModels implements provider.ModelVerifier. The answer is authoritative
// only for a ChatGPT login on OpenAI's own endpoint: that service refuses every
// model outside the account's catalog, including ones the binary still bundles.
// An API key reaches models Codex does not list, and a custom model provider has
// names of its own, so neither can be checked.
//
// The catalog is read on every call, never remembered: it changes under a
// running daemon.
func (a *Adapter) KnownModels(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) ([]provider.KnownModel, bool) {
	bin := a.ResolveBinary(inst)
	if bin == "" || !usesOpenAIEndpoint(ctx, inst, h, workDir) {
		return nil, false
	}
	status, err := h.Probe(ctx, a.probeCommand(inst, bin, "login", "status"))
	if err != nil || !strings.Contains(strings.ToLower(string(status)), "using chatgpt") {
		return nil, false
	}
	out, err := h.Probe(ctx, a.probeCommand(inst, bin, "debug", "models"))
	if err != nil {
		return nil, false
	}
	var cat modelCatalog
	if err := decodeJSON(out, &cat); err != nil || len(cat.Models) == 0 || !fetchedLive(ctx, inst, h, cat) {
		return nil, false
	}
	models := make([]provider.KnownModel, 0, len(cat.Models))
	for _, m := range cat.Models {
		models = append(models, provider.KnownModel{ID: m.Slug, Hidden: m.Visibility == "hide"})
	}
	return models, true
}

// fetchedLive reports whether cat is the account's catalog. When Codex cannot
// fetch one, `codex debug models` prints an old or the bundled list instead and
// still succeeds. The evidence is the cache Codex writes on every fetch: it must
// be recent and hold the same models.
func fetchedLive(ctx context.Context, inst provider.Instance, h provider.Host, cat modelCatalog) bool {
	data, err := readHomeFile(ctx, h, inst, modelsCacheFile, modelsCacheLimit)
	if err != nil {
		return false
	}
	var cache struct {
		FetchedAt time.Time `json:"fetched_at"`
		modelCatalog
	}
	if err := json.Unmarshal(data, &cache); err != nil || time.Since(cache.FetchedAt).Abs() > liveCatalogAge {
		return false
	}
	return slices.Equal(cat.slugs(), cache.slugs())
}

// slugs returns the catalog's model ids, sorted.
func (c modelCatalog) slugs() []string {
	ids := make([]string, 0, len(c.Models))
	for _, m := range c.Models {
		ids = append(ids, m.Slug)
	}
	slices.Sort(ids)
	return ids
}

// usesOpenAIEndpoint reports whether a run in workDir is known to go to OpenAI's
// own service. A configuration that cannot be read counts as a no.
//
// The process environment stands in for the daemon's, which starts the run. The
// two differ only for a command typed into a shell that sets these variables.
func usesOpenAIEndpoint(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) bool {
	native := inst.Execution.IsNative()
	for _, name := range endpointEnv {
		if inst.Env[name] != "" || (native && os.Getenv(name) != "") {
			return false
		}
	}
	if !keepsOpenAIEndpoint(readConfigFile(ctx, h, inst)) {
		return false
	}
	dir, err := h.WorkDir(ctx, workDir)
	if err != nil {
		return false
	}
	// Codex also reads the machine's configuration, and that of the project,
	// from its root down to the working directory. Whether it trusts the project
	// is not asked: a file that would change the endpoint is reason enough.
	files := []string{"/etc/codex/config.toml"}
	join, parent := path.Join, path.Dir
	if native {
		join, parent = filepath.Join, filepath.Dir
	}
	for dir != "" {
		files = append(files, join(dir, ".codex", "config.toml"))
		up := parent(dir)
		if up == dir {
			break
		}
		dir = up
	}
	for _, file := range files {
		if !keepsOpenAIEndpoint(h.ReadFile(ctx, file, configFileLimit)) {
			return false
		}
	}
	return true
}

// keepsOpenAIEndpoint reports whether a configuration file, as it was read,
// leaves runs on OpenAI's own service with Codex's own catalog. A missing file
// does.
func keepsOpenAIEndpoint(data []byte, err error) bool {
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
