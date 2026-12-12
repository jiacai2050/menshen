package menshen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigSingleProviderSynthesizesDefaultModelRoute(t *testing.T) {
	cfg := loadTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "sk-test"

[storage]
path = "./test.db"
`)

	provider, ok := cfg.Providers["openai"]
	if !ok {
		t.Fatalf("Providers = %v, want provider openai", cfg.Providers)
	}
	if got := provider.Name; got != "openai" {
		t.Fatalf("Name = %q, want openai", got)
	}

	targets, ok := cfg.ModelRoutes["*"]
	if !ok || len(targets) != 1 {
		t.Fatalf("Models = %v, want synthesized '*' route", cfg.ModelRoutes)
	}
	if targets[0].Provider != "openai" || targets[0].EffectiveWeight() != 1 {
		t.Fatalf("synthesized target = %+v, want {Provider:openai Weight:1}", targets[0])
	}
}

func TestLoadConfigRequiresModelsWhenMultipleProvidersConfigured(t *testing.T) {
	_, err := LoadConfig(writeTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"

[providers.deepseek]
base_url = "https://api.deepseek.com"

[storage]
path = "./test.db"
`))
	if err == nil || !strings.Contains(err.Error(), "config.model_routes is required when multiple providers are configured") {
		t.Fatalf("LoadConfig() error = %v, want models required validation", err)
	}
}

func TestLoadConfigModelsInlineAndExpandedSyntax(t *testing.T) {
	cfg := loadTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"

[providers.deepseek]
base_url = "https://api.deepseek.com"

[providers.openrouter]
base_url = "https://openrouter.ai/api/v1"

[model_routes]
"gpt-*" = [
  { provider = "openai", weight = 8 },
  { provider = "openrouter", model = "openai/gpt-$1", weight = 2 },
]

[[model_routes.coding]]
provider = "deepseek"
model = "deepseek-chat"

[[model_routes.coding]]
provider = "openrouter"
model = "deepseek/deepseek-chat"
weight = 0

[storage]
path = "./test.db"
`)

	gptTargets := cfg.ModelRoutes["gpt-*"]
	if len(gptTargets) != 2 || gptTargets[0].EffectiveWeight() != 8 || gptTargets[1].Model != "openai/gpt-$1" {
		t.Fatalf("gpt-* targets = %+v", gptTargets)
	}

	codingTargets := cfg.ModelRoutes["coding"]
	if len(codingTargets) != 2 {
		t.Fatalf("coding targets = %+v, want 2 targets", codingTargets)
	}
	if codingTargets[0].EffectiveWeight() != 1 {
		t.Fatalf("codingTargets[0] weight = %d, want default weight=1", codingTargets[0].EffectiveWeight())
	}
	if codingTargets[1].EffectiveWeight() != 0 {
		t.Fatalf("codingTargets[1] weight = %d, want explicit weight=0", codingTargets[1].EffectiveWeight())
	}
}

func TestLoadConfigModelsValidationErrors(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "unknown provider in target",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"*" = [{ provider = "missing" }]
`,
			wantErr: `unknown provider "missing"`,
		},
		{
			name: "negative target weight",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"*" = [{ provider = "openai", weight = -1 }]
`,
			wantErr: "weight must not be negative",
		},
		{
			name: "empty target list",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"*" = []
`,
			wantErr: "must contain at least one target",
		},
		{
			name: "only zero-weight targets without positive weight",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"*" = [{ provider = "openai", weight = 0 }]
`,
			wantErr: "must contain at least one target with positive weight",
		},
		{
			name: "target contains asterisk instead of dollar placeholder",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"gpt-*" = [{ provider = "openai", model = "openai/gpt-*" }]
`,
			wantErr: `must not contain "*"`,
		},
		{
			name: "capture index out of range on exact pattern",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"gpt-4o" = [{ provider = "openai", model = "openai/$1" }]
`,
			wantErr: `references $1, but pattern "gpt-4o" only has 0 "*" wildcard(s)`,
		},
		{
			name: "capture index out of range on single wildcard pattern",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"gpt-*" = [{ provider = "openai", model = "openai/$2" }]
`,
			wantErr: `references $2, but pattern "gpt-*" only has 1 "*" wildcard(s)`,
		},
		{
			name: "pattern with trailing whitespace",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"gpt-* " = [{ provider = "openai" }]
`,
			wantErr: "must not have leading or trailing whitespace",
		},
		{
			name: "invalid dollar placeholder",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[model_routes]
"gpt-*" = [{ provider = "openai", model = "openai/$model" }]
`,
			wantErr: "invalid placeholder",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadConfig(writeTestConfig(t, tt.toml+`
[storage]
path = "./test.db"
`))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadConfig() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadConfigDefaultsDashboardListen(t *testing.T) {
	cfg := loadTestConfig(t, `
	[providers.openai]
	base_url = "https://api.openai.com/v1"
	api_key = "sk-test"

	[storage]
	path = "./test.db"
	`)

	if got := cfg.DashboardListen; got != "localhost:8081" {
		t.Fatalf("DashboardListen = %q, want localhost:8081", got)
	}
}

func TestLoadConfigRejectsInvalidProviderName(t *testing.T) {
	for _, badName := range []string{`"my provider"`, `"my.provider"`, `"my@provider"`} {
		_, err := LoadConfig(writeTestConfig(t, `
[providers.`+badName+`]
base_url = "https://api.openai.com/v1"
api_key = "sk-test"

[storage]
path = "./test.db"
`))
		if err == nil || !strings.Contains(err.Error(), "name must match") {
			t.Fatalf("LoadConfig() with name %s error = %v, want provider name validation", badName, err)
		}
	}
}

func TestLoadConfigRejectsDuplicateProviderName(t *testing.T) {
	_, err := LoadConfig(writeTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "sk-test"

[providers.openai]
base_url = "https://api.openai.com/v2"
api_key = "sk-test"

[storage]
path = "./test.db"
`))
	if err == nil {
		t.Fatalf("LoadConfig() error = nil, want duplicate provider name rejection")
	}
}

func TestLoadConfigCapabilitiesDefaultAndValidation(t *testing.T) {
	// 1. Default to openai-completions
	cfg := loadTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"
api_key = "sk-test"

[storage]
path = "./test.db"
`)
	provider := cfg.Providers["openai"]
	if len(provider.Capabilities) != 1 || provider.Capabilities[0] != CapOpenAICompletions {
		t.Fatalf("Capabilities want [%s], got %v", CapOpenAICompletions, provider.Capabilities)
	}

	// 2. Explicit capabilities
	cfg2 := loadTestConfig(t, `
[providers.claude]
base_url = "https://api.anthropic.com/v1"
api_key = "sk-test"
capabilities = ["anthropic-messages"]

[storage]
path = "./test.db"
`)
	provider2 := cfg2.Providers["claude"]
	if len(provider2.Capabilities) != 1 || provider2.Capabilities[0] != CapAnthropicMessages {
		t.Fatalf("Capabilities want [%s], got %v", CapAnthropicMessages, provider2.Capabilities)
	}
	if !provider2.HasCapability(CapAnthropicMessages) {
		t.Error("expected HasCapability(CapAnthropicMessages) = true")
	}
	if provider2.HasCapability(CapOpenAICompletions) {
		t.Error("expected HasCapability(CapOpenAICompletions) = false")
	}

	// 3. Reject unknown capability
	_, err := LoadConfig(writeTestConfig(t, `
[providers.bad]
base_url = "https://api.example.com"
api_key = "sk-test"
capabilities = ["unsupported-cap"]

[storage]
path = "./test.db"
`))
	if err == nil || !strings.Contains(err.Error(), "unknown capability") {
		t.Fatalf("LoadConfig() error = %v, want unknown capability error", err)
	}
}

func TestLoadConfigProviderTimeout(t *testing.T) {
	cfg := loadTestConfig(t, `
[providers.default_timeout]
base_url = "https://default.example"

[providers.zero_timeout]
base_url = "https://zero.example"
timeout = "0s"

[providers.custom_timeout]
base_url = "https://custom.example"
timeout = "45s"

[providers.string_timeout]
base_url = "https://string.example"
timeout = "1m30s"

[providers.minute_timeout]
base_url = "https://minute.example"
timeout = "5m"

[model_routes]
"*" = [{ provider = "default_timeout" }]

[storage]
path = "./test.db"
`)

	if got := cfg.Providers["default_timeout"].EffectiveTimeout(); got != 300*time.Second {
		t.Fatalf("default EffectiveTimeout() = %v, want 300s", got)
	}
	if got := cfg.Providers["zero_timeout"].EffectiveTimeout(); got != 0 {
		t.Fatalf("zero EffectiveTimeout() = %v, want 0", got)
	}
	if got := cfg.Providers["custom_timeout"].EffectiveTimeout(); got != 45*time.Second {
		t.Fatalf("custom EffectiveTimeout() = %v, want 45s", got)
	}
	if got := cfg.Providers["string_timeout"].EffectiveTimeout(); got != 90*time.Second {
		t.Fatalf("string EffectiveTimeout() = %v, want 1m30s", got)
	}
	if got := cfg.Providers["minute_timeout"].EffectiveTimeout(); got != 5*time.Minute {
		t.Fatalf("minute EffectiveTimeout() = %v, want 5m", got)
	}

	_, err := LoadConfig(writeTestConfig(t, `
[providers.bad]
base_url = "https://bad.example"
timeout = "-1s"

[storage]
path = "./test.db"
`))
	if err == nil || !strings.Contains(err.Error(), "timeout must not be negative") {
		t.Fatalf("LoadConfig() error = %v, want negative timeout error", err)
	}

	_, err = LoadConfig(writeTestConfig(t, `
[providers.bad]
base_url = "https://bad.example"
timeout = "abc"

[storage]
path = "./test.db"
`))
	if err == nil || !strings.Contains(err.Error(), "invalid duration") {
		t.Fatalf("LoadConfig() error = %v, want invalid duration error", err)
	}
}

func TestLoadConfigCacheMaxAge(t *testing.T) {
	cfg := loadTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"

[cache]
max_age = "24h"

[storage]
path = "./test.db"
`)
	if got := cfg.Cache.MaxAge.Seconds(); got != 86400 {
		t.Fatalf("max_age Seconds() = %d, want 86400", got)
	}

	cfg = loadTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"

[cache]
max_age = "1h"

[storage]
path = "./test.db"
`)
	if got := cfg.Cache.MaxAge.Seconds(); got != 3600 {
		t.Fatalf("max_age Seconds() = %d, want 3600", got)
	}

	_, err := LoadConfig(writeTestConfig(t, `
[providers.openai]
base_url = "https://api.openai.com/v1"

[cache]
max_age = "-1h"
`))
	if err == nil || !strings.Contains(err.Error(), "max_age must not be negative") {
		t.Fatalf("LoadConfig() error = %v, want negative max_age error", err)
	}
}

func TestLoadConfigRejectsUnknownFieldsAndNegativeLimits(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		wantErr string
	}{
		{
			name: "removed upstream section",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[upstream]
timeout = 60
`,
			wantErr: "upstream",
		},
		{
			name: "removed provider weight",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
weight = 1
`,
			wantErr: "weight",
		},
		{
			name: "removed logging section",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[logging]
log_request_body = false
`,
			wantErr: "logging",
		},
		{
			name: "invalid toml syntax",
			toml: `
[providers.openai]
base_url = "unterminated
`,
			wantErr: "unterminated",
		},
		{
			name: "negative retention_days",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[storage]
path = "./test.db"
retention_days = -1
`,
			wantErr: "retention_days must not be negative",
		},
		{
			name: "negative max_body_bytes",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[cache]
max_body_bytes = "-1B"
`,
			wantErr: "invalid size",
		},
		{
			name: "integer max_body_bytes rejected",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[cache]
max_body_bytes = 5242880
`,
			wantErr: "invalid size",
		},
		{
			name: "negative max_age",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
[cache]
max_age = "-1s"
`,
			wantErr: "max_age must not be negative",
		},
		{
			name: "integer timeout rejected",
			toml: `
[providers.openai]
base_url = "https://api.openai.com/v1"
timeout = 300
`,
			wantErr: "invalid duration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := LoadConfig(writeTestConfig(t, tt.toml))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("LoadConfig() error = %v, want substring %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadExampleConfig(t *testing.T) {
	if _, err := LoadConfig(filepath.Join("..", "docs", "configs", "example.toml")); err != nil {
		t.Fatalf("LoadConfig(docs/configs/example.toml) error = %v", err)
	}
}

func loadTestConfig(t *testing.T, content string) Config {
	t.Helper()

	cfg, err := LoadConfig(writeTestConfig(t, content))
	if err != nil {
		t.Fatalf("LoadConfig() error = %v", err)
	}

	return cfg
}

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(content)), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	return path
}
