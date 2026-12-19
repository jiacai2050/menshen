package menshen

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

const (
	defaultProviderTimeoutSec  = 300
	defaultMaxIdleConnsPerHost = 8
)

type Config struct {
	Listen          string                    `toml:"listen"`
	DashboardListen string                    `toml:"dashboard_listen"`
	Verbose         bool                      `toml:"verbose"`
	Auth            AuthConfig                `toml:"auth"`
	Providers       map[string]ProviderConfig `toml:"providers"`
	ModelRoutes     map[string][]ModelTarget  `toml:"model_routes"`
	Storage         StorageConfig             `toml:"storage"`
	Cache           CacheConfig               `toml:"cache"`
}

type AuthConfig struct {
	Enable   bool   `toml:"enable"`
	User     string `toml:"user"`
	Password string `toml:"password"`
	Token    string `toml:"token"`
}

// providerNamePattern restricts provider names (the TOML table key) to
// bare-key style identifiers so they are safe in logs and the SQLite schema.
var providerNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type ProviderConfig struct {
	Name         string            `toml:"-"` // set from the providers table key at load time
	BaseURL      string            `toml:"base_url"`
	APIKey       string            `toml:"api_key"`
	Headers      map[string]string `toml:"headers"`
	Proxy        string            `toml:"proxy"`
	Timeout      *Duration         `toml:"timeout"`
	Capabilities []string          `toml:"capabilities"`
}

func Timeout(seconds int) *Duration {
	d := Duration(time.Duration(seconds) * time.Second)
	return &d
}

func (p ProviderConfig) EffectiveTimeout() time.Duration {
	if p.Timeout == nil {
		return defaultProviderTimeoutSec * time.Second
	}
	return time.Duration(*p.Timeout)
}

func (p ProviderConfig) HasCapability(capName string) bool {
	if len(p.Capabilities) == 0 {
		return capName == CapOpenAICompletions
	}
	return slices.Contains(p.Capabilities, capName)
}

type StorageConfig struct {
	Path          string `toml:"path"`
	RetentionDays int    `toml:"retention_days"`
}

type CacheConfig struct {
	Enable       bool     `toml:"enable"`
	MaxBodyBytes ByteSize `toml:"max_body_bytes"`
	MaxAge       Duration `toml:"max_age"`
}

type CLIOptions struct {
	ConfigPath  string
	Version     bool
	GenConfig   bool
	AgyHook     bool
	CopilotHook bool
}

func ParseCLI(args []string, output io.Writer) (CLIOptions, error) {
	options := CLIOptions{ConfigPath: "config.toml"}

	flagSet := flag.NewFlagSet(filepath.Base(args[0]), flag.ContinueOnError)
	flagSet.SetOutput(output)
	flagSet.StringVar(&options.ConfigPath, "config", options.ConfigPath, "path to TOML config file")
	flagSet.BoolVar(&options.Version, "version", false, "print version information")
	flagSet.BoolVar(&options.GenConfig, "gen-config", false, "print default config to stdout")
	flagSet.BoolVar(&options.AgyHook, "agy-hook", false, "run as an Antigravity PostInvocation hook (reads stdin, ingests to menshen)")
	flagSet.BoolVar(&options.CopilotHook, "copilot-hook", false, "run as a GitHub Copilot CLI hook (reads stdin, ingests to menshen)")

	if err := flagSet.Parse(args[1:]); err != nil {
		return options, err
	}

	if flagSet.NArg() != 0 {
		return options, fmt.Errorf("unexpected positional arguments: %s", strings.Join(flagSet.Args(), " "))
	}

	return options, nil
}

func LoadConfig(path string) (Config, error) {
	cfg := Config{
		Listen:          ":8080",
		DashboardListen: "localhost:8081",
		Storage: StorageConfig{
			Path:          "./data/menshen.db",
			RetentionDays: 90,
		},
		Cache: CacheConfig{
			Enable:       true,
			MaxBodyBytes: 5 << 20,
		},
	}

	content, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("read config %s: %w", path, err)
	}

	dec := toml.NewDecoder(bytes.NewReader(content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		var strictErr *toml.StrictMissingError
		if errors.As(err, &strictErr) {
			return cfg, fmt.Errorf("parse config %s:\n%s", path, strings.TrimSpace(strictErr.String()))
		}
		var decodeErr *toml.DecodeError
		if errors.As(err, &decodeErr) {
			return cfg, fmt.Errorf("parse config %s:\n%s", path, strings.TrimSpace(decodeErr.String()))
		}
		return cfg, fmt.Errorf("parse config %s: %w", path, err)
	}

	if strings.TrimSpace(cfg.Listen) == "" {
		return cfg, fmt.Errorf("config.listen is required")
	}
	if strings.TrimSpace(cfg.DashboardListen) == "" {
		return cfg, fmt.Errorf("config.dashboard_listen is required")
	}

	if cfg.Auth.Enable {
		cfg.Auth.Password = os.ExpandEnv(cfg.Auth.Password)
		cfg.Auth.Token = os.ExpandEnv(cfg.Auth.Token)

		if strings.TrimSpace(cfg.Auth.User) == "" {
			return cfg, fmt.Errorf("config.auth.user is required when auth is enabled")
		}
		if strings.TrimSpace(cfg.Auth.Password) == "" {
			return cfg, fmt.Errorf("config.auth.password is required when auth is enabled")
		}
		if strings.TrimSpace(cfg.Auth.Token) == "" {
			return cfg, fmt.Errorf("config.auth.token is required when auth is enabled")
		}
	}

	if len(cfg.Providers) == 0 {
		return cfg, fmt.Errorf("config.providers must contain at least one provider")
	}

	for name, provider := range cfg.Providers {
		if !providerNamePattern.MatchString(name) {
			return cfg, fmt.Errorf("config.providers.%s: name must match %s", name, providerNamePattern)
		}
		provider.Name = name
		provider.APIKey = os.ExpandEnv(provider.APIKey)
		if len(provider.Headers) > 0 {
			expandedHeaders := make(map[string]string, len(provider.Headers))
			for k, v := range provider.Headers {
				expandedHeaders[k] = os.ExpandEnv(v)
			}
			provider.Headers = expandedHeaders
		}

		if strings.TrimSpace(provider.BaseURL) == "" {
			return cfg, fmt.Errorf("config.providers.%s.base_url is required", name)
		}

		parsed, err := url.Parse(provider.BaseURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return cfg, fmt.Errorf("config.providers.%s.base_url is invalid", name)
		}

		provider.BaseURL = strings.TrimRight(provider.BaseURL, "/")

		if provider.Proxy != "" {
			expanded := os.ExpandEnv(provider.Proxy)
			proxyParsed, err := url.Parse(expanded)
			if err != nil || proxyParsed.Scheme == "" || proxyParsed.Host == "" {
				return cfg, fmt.Errorf("config.providers.%s.proxy is invalid", name)
			}
			provider.Proxy = proxyParsed.String()
		}

		if provider.Timeout != nil && *provider.Timeout < 0 {
			return cfg, fmt.Errorf("config.providers.%s.timeout must not be negative", name)
		}

		if len(provider.Capabilities) == 0 {
			provider.Capabilities = []string{CapOpenAICompletions}
		} else {
			for _, capName := range provider.Capabilities {
				if capName != CapOpenAICompletions && capName != CapAnthropicMessages {
					return cfg, fmt.Errorf("config.providers.%s.capabilities: unknown capability %q", name, capName)
				}
			}
		}

		cfg.Providers[name] = provider
	}

	normalizedRoutes, _, err := compileModelRouter(cfg.Providers, cfg.ModelRoutes)
	if err != nil {
		return cfg, err
	}
	cfg.ModelRoutes = normalizedRoutes

	if cfg.Storage.RetentionDays < 0 {
		return cfg, fmt.Errorf("config.storage.retention_days must not be negative")
	}
	if cfg.Cache.MaxBodyBytes < 0 {
		return cfg, fmt.Errorf("config.cache.max_body_bytes must not be negative")
	}
	if cfg.Cache.MaxAge < 0 {
		return cfg, fmt.Errorf("config.cache.max_age must not be negative")
	}

	expandedStoragePath := strings.TrimSpace(os.ExpandEnv(cfg.Storage.Path))
	if expandedStoragePath == "" {
		return cfg, fmt.Errorf("config.storage.path is required")
	}
	cfg.Storage.Path = expandedStoragePath

	return cfg, nil
}

// EffectiveConfigView is a sanitized, JSON-friendly snapshot of the running
// gateway configuration for display in the embedded dashboard.
type EffectiveConfigView struct {
	Listen          string                    `json:"listen"`
	DashboardListen string                    `json:"dashboard_listen"`
	Verbose         bool                      `json:"verbose"`
	Auth            EffectiveAuthConfig       `json:"auth"`
	Storage         EffectiveStorageConfig    `json:"storage"`
	Cache           EffectiveCacheConfig      `json:"cache"`
	Providers       []EffectiveProviderConfig `json:"providers"`
	ModelRoutes     []EffectiveModelRoute     `json:"model_routes"`
	TOML            string                    `json:"toml"`
}

type EffectiveAuthConfig struct {
	Enable   bool   `json:"enable"`
	User     string `json:"user"`
	Password string `json:"password"`
	Token    string `json:"token"`
}

type EffectiveStorageConfig struct {
	Path          string `json:"path"`
	RetentionDays int    `json:"retention_days"`
}

type EffectiveCacheConfig struct {
	Enable       bool  `json:"enable"`
	MaxBodyBytes int64 `json:"max_body_bytes"`
	MaxAge       int64 `json:"max_age"`
}

type EffectiveProviderConfig struct {
	Name           string            `json:"name"`
	BaseURL        string            `json:"base_url"`
	APIKey         string            `json:"api_key"`
	HasAPIKey      bool              `json:"has_api_key"`
	TimeoutSeconds int               `json:"timeout_seconds"`
	Capabilities   []string          `json:"capabilities"`
	Proxy          string            `json:"proxy"`
	Headers        map[string]string `json:"headers,omitempty"`
}

type EffectiveModelRoute struct {
	Pattern string                 `json:"pattern"`
	Targets []EffectiveModelTarget `json:"targets"`
}

type EffectiveModelTarget struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Weight   int    `json:"weight"`
}

// EffectiveView builds a sanitized snapshot of cfg with defaults resolved and
// all secrets masked.
func (c Config) EffectiveView() EffectiveConfigView {
	redactedAuth := AuthConfig{
		Enable:   c.Auth.Enable,
		User:     c.Auth.User,
		Password: maskPassword(c.Auth.Password),
		Token:    maskSecret(c.Auth.Token),
	}

	providerNames := slices.Sorted(maps.Keys(c.Providers))
	providers := make([]EffectiveProviderConfig, 0, len(providerNames))
	redactedProviders := make(map[string]ProviderConfig, len(providerNames))

	for _, name := range providerNames {
		p := c.Providers[name]
		timeoutSec := int(p.EffectiveTimeout() / time.Second)
		caps := p.Capabilities
		if len(caps) == 0 {
			caps = []string{CapOpenAICompletions}
		} else {
			caps = slices.Clone(caps)
		}
		maskedKey := maskSecret(p.APIKey)
		maskedProxy := maskProxyURL(p.Proxy)
		maskedHeaders := maskHeaders(p.Headers)

		providers = append(providers, EffectiveProviderConfig{
			Name:           name,
			BaseURL:        p.BaseURL,
			APIKey:         maskedKey,
			HasAPIKey:      p.APIKey != "",
			TimeoutSeconds: timeoutSec,
			Capabilities:   caps,
			Proxy:          maskedProxy,
			Headers:        maskedHeaders,
		})

		redactedProviders[name] = ProviderConfig{
			Name:         name,
			BaseURL:      p.BaseURL,
			APIKey:       maskedKey,
			Headers:      maskedHeaders,
			Proxy:        maskedProxy,
			Timeout:      Timeout(timeoutSec),
			Capabilities: caps,
		}
	}

	routePatterns := slices.SortedFunc(maps.Keys(c.ModelRoutes), compareRoutePatterns)
	routes := make([]EffectiveModelRoute, 0, len(routePatterns))
	redactedRoutes := make(map[string][]ModelTarget, len(routePatterns))

	for _, pattern := range routePatterns {
		rawTargets := c.ModelRoutes[pattern]
		targets := make([]EffectiveModelTarget, 0, len(rawTargets))
		redactedTargets := make([]ModelTarget, 0, len(rawTargets))
		for _, t := range rawTargets {
			w := t.EffectiveWeight()
			targets = append(targets, EffectiveModelTarget{
				Provider: t.Provider,
				Model:    t.Model,
				Weight:   w,
			})
			redactedTargets = append(redactedTargets, ModelTarget{
				Provider: t.Provider,
				Model:    t.Model,
				Weight:   Weight(w),
			})
		}
		routes = append(routes, EffectiveModelRoute{
			Pattern: pattern,
			Targets: targets,
		})
		redactedRoutes[pattern] = redactedTargets
	}

	redactedCfg := Config{
		Listen:          c.Listen,
		DashboardListen: c.DashboardListen,
		Verbose:         c.Verbose,
		Auth:            redactedAuth,
		Providers:       redactedProviders,
		ModelRoutes:     redactedRoutes,
		Storage:         c.Storage,
		Cache:           c.Cache,
	}

	var tomlText string
	if raw, err := toml.Marshal(redactedCfg); err == nil {
		tomlText = strings.TrimSpace(string(raw))
	}

	return EffectiveConfigView{
		Listen:          c.Listen,
		DashboardListen: c.DashboardListen,
		Verbose:         c.Verbose,
		Auth: EffectiveAuthConfig{
			Enable:   redactedAuth.Enable,
			User:     redactedAuth.User,
			Password: redactedAuth.Password,
			Token:    redactedAuth.Token,
		},
		Storage: EffectiveStorageConfig{
			Path:          c.Storage.Path,
			RetentionDays: c.Storage.RetentionDays,
		},
		Cache: EffectiveCacheConfig{
			Enable:       c.Cache.Enable,
			MaxBodyBytes: int64(c.Cache.MaxBodyBytes),
			MaxAge:       c.Cache.MaxAge.Seconds(),
		},
		Providers:   providers,
		ModelRoutes: routes,
		TOML:        tomlText,
	}
}

// compareRoutePatterns orders model route patterns in matching precedence:
// exact patterns first, then wildcards by longest literal length, then "*".
func compareRoutePatterns(a, b string) int {
	rank := func(p string) int {
		if p == "*" {
			return 2
		}
		if strings.Contains(p, "*") {
			return 1
		}
		return 0
	}
	if d := cmp.Compare(rank(a), rank(b)); d != 0 {
		return d
	}
	if rank(a) == 1 {
		litA := len(strings.ReplaceAll(a, "*", ""))
		litB := len(strings.ReplaceAll(b, "*", ""))
		if d := cmp.Compare(litB, litA); d != 0 {
			return d
		}
	}
	return cmp.Compare(a, b)
}

func maskPassword(v string) string {
	if v == "" {
		return ""
	}
	return "********"
}

func maskSecret(v string) string {
	if v == "" {
		return ""
	}
	if len(v) <= 8 {
		return "********"
	}
	return v[:3] + "..." + v[len(v)-4:]
}

func maskProxyURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "********"
	}
	return u.Redacted()
}

func maskHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if isSensitiveHeader(k) {
			out[k] = maskSecret(v)
		} else {
			out[k] = v
		}
	}
	return out
}

func isSensitiveHeader(name string) bool {
	lower := strings.ToLower(name)
	for _, kw := range []string{"authorization", "api-key", "apikey", "token", "secret", "password", "cookie", "credential"} {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}
