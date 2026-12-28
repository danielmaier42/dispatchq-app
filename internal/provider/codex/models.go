package codex

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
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
func (a *Adapter) KnownModels(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) ([]provider.KnownModel, error) {
	models, err := a.accountCatalog(ctx, inst, h, workDir)
	if err != nil {
		return nil, err
	}
	return models, nil
}

// accountCatalog is KnownModels, except that with errNoCatalog it also returns
// what Codex printed instead of the live catalog, if anything. That is good
// enough to suggest a model or to resolve an alias, never to refuse a name.
func (a *Adapter) accountCatalog(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) ([]provider.KnownModel, error) {
	bin := a.ResolveBinary(inst)
	if bin == "" {
		return nil, nil
	}
	if openAI, err := usesOpenAIEndpoint(ctx, inst, h, workDir); err != nil || !openAI {
		return nil, err
	}
	status, err := h.Probe(ctx, a.probeCommand(inst, bin, "login", "status"))
	if err != nil && !saysNotLoggedIn(string(status)) {
		return nil, errNoLogin
	}
	if !strings.Contains(strings.ToLower(string(status)), "using chatgpt") {
		return nil, nil
	}
	out, err := h.Probe(ctx, a.probeCommand(inst, bin, "debug", "models"))
	if err != nil {
		return nil, errNoCatalog
	}
	var cat modelCatalog
	if err := decodeJSON(out, &cat); err != nil || len(cat.Models) == 0 {
		return nil, errNoCatalog
	}
	if !a.fetchedLive(ctx, inst, h, cat) {
		return known(cat.Models), errNoCatalog
	}
	return known(cat.Models), nil
}

var (
	// errNoCatalog is a ChatGPT login whose catalog could not be had live.
	errNoCatalog = errors.New("catalog not available")
	// errNoLogin is an instance on OpenAI's endpoint that did not say how it is
	// signed in.
	errNoLogin = errors.New("login status not available")
)

// fetchedLive reports whether cat is the account's catalog. When Codex cannot
// fetch one, `codex debug models` prints an old or the bundled list instead and
// still succeeds. The evidence is the cache Codex writes on every fetch: it must
// be recent and hold the same models.
func (a *Adapter) fetchedLive(ctx context.Context, inst provider.Instance, h provider.Host, cat modelCatalog) bool {
	data, err := readHomeFile(ctx, h, inst, modelsCacheFile, modelsCacheLimit)
	if err != nil {
		return false
	}
	var cache struct {
		FetchedAt time.Time `json:"fetched_at"`
		modelCatalog
	}
	if err := json.Unmarshal(data, &cache); err != nil {
		return false
	}
	now := time.Now
	if a.now != nil {
		now = a.now
	}
	return now().Sub(cache.FetchedAt).Abs() <= liveCatalogAge && slices.Equal(cat.slugs(), cache.slugs())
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
// own service. The error names a configuration that could not be read.
//
// The process environment stands in for the daemon's, which starts the run. The
// two differ only for a command typed into a shell that sets these variables.
func usesOpenAIEndpoint(ctx context.Context, inst provider.Instance, h provider.Host, workDir string) (bool, error) {
	native := inst.Execution.IsNative()
	for _, name := range endpointEnv {
		if inst.Env[name] != "" || (native && os.Getenv(name) != "") {
			return false, nil
		}
	}
	for _, name := range configFiles {
		data, err := readHomeFile(ctx, h, inst, name, configFileLimit)
		if ok, err := keepsOpenAIEndpoint(data, err); err != nil || !ok {
			return false, err
		}
	}
	dir, err := h.WorkDir(ctx, workDir)
	if err != nil {
		return false, err
	}
	for _, file := range outerConfigFiles(ctx, h, dir) {
		data, err := h.ReadFile(ctx, file, configFileLimit)
		if ok, err := keepsOpenAIEndpoint(data, err); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// configFiles are the user's configuration and the one an administrator puts
// over it. Codex looks for both in its home (the second on Windows only) and in
// the machine's configuration directory.
var configFiles = []string{"config.toml", "managed_config.toml"}

// outerConfigFiles lists the configuration files besides those of the Codex home
// that can apply to a run in dir: the machine's, and the project's from its root
// down to dir. Every folder above dir counts, as does a project Codex does not
// trust: a file that would change the endpoint is reason enough not to check.
func outerConfigFiles(ctx context.Context, h provider.Host, dir string) []string {
	native := h.Execution().IsNative()
	join, parent := path.Join, path.Dir
	system, home := "/etc/codex", ""
	if native {
		join, parent = filepath.Join, filepath.Dir
		system = systemConfigDir(runtime.GOOS, os.Getenv("ProgramData"))
		home, _ = os.UserHomeDir()
	}
	var files []string
	for _, name := range configFiles {
		files = append(files, join(system, name))
	}
	for at := dir; at != ""; at = parent(at) {
		// ~/.codex is the default Codex home, not a project's folder, unless the
		// home directory is the working directory or a repository around it.
		if at != home || at == dir || exists(ctx, h, join(at, ".git")) {
			files = append(files, join(at, ".codex", "config.toml"))
		}
		if parent(at) == at {
			break
		}
	}
	return files
}

// systemConfigDir is where Codex reads this computer's configuration.
func systemConfigDir(goos, programData string) string {
	if goos != "windows" {
		return "/etc/codex"
	}
	if programData == "" {
		programData = `C:\ProgramData`
	}
	return filepath.Join(programData, "OpenAI", "Codex")
}

// exists reports whether path is there, as a file or a folder.
func exists(ctx context.Context, h provider.Host, path string) bool {
	_, err := h.ReadFile(ctx, path, 1)
	return !errors.Is(err, fs.ErrNotExist)
}

// keepsOpenAIEndpoint reports whether a configuration file, as it was read,
// leaves runs on OpenAI's own service with Codex's own catalog. A missing file
// does.
func keepsOpenAIEndpoint(data []byte, err error) (bool, error) {
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	var cfg struct {
		ModelProvider    string `toml:"model_provider"`
		Profile          string `toml:"profile"`
		OpenAIBaseURL    string `toml:"openai_base_url"`
		ChatGPTBaseURL   string `toml:"chatgpt_base_url"`
		ModelCatalogJSON string `toml:"model_catalog_json"`
	}
	if err != nil || toml.Unmarshal(data, &cfg) != nil {
		return false, errors.New("configuration not readable")
	}
	// A profile can set any of the other keys.
	return (cfg.ModelProvider == "" || cfg.ModelProvider == "openai") &&
		cfg.Profile == "" && cfg.OpenAIBaseURL == "" && cfg.ChatGPTBaseURL == "" && cfg.ModelCatalogJSON == "", nil
}
