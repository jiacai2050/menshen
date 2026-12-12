package menshen

import (
	"bytes"
	"flag"
	"fmt"
	"io"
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
	Timeout      *int              `toml:"timeout"`
	Capabilities []string          `toml:"capabilities"`
}

func Timeout(seconds int) *int {
	return &seconds
}

func (p ProviderConfig) EffectiveTimeout() time.Duration {
	if p.Timeout == nil {
		return defaultProviderTimeoutSec * time.Second
	}
	return time.Duration(*p.Timeout) * time.Second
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
	Enable       bool  `toml:"enable"`
	MaxBodyBytes int64 `toml:"max_body_bytes"`
	MaxAge       int64 `toml:"max_age"`
}

type CLIOptions struct {
	ConfigPath string
	Version    bool
	GenConfig  bool
}

func ParseCLI(args []string, output io.Writer) (CLIOptions, error) {
	options := CLIOptions{ConfigPath: "config.toml"}

	flagSet := flag.NewFlagSet(filepath.Base(args[0]), flag.ContinueOnError)
	flagSet.SetOutput(output)
	flagSet.StringVar(&options.ConfigPath, "config", options.ConfigPath, "path to TOML config file")
	flagSet.BoolVar(&options.Version, "version", false, "print version information")
	flagSet.BoolVar(&options.GenConfig, "gen-config", false, "print default config to stdout")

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
