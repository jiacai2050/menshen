package menshen

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPickPassthroughProviderSkipsUnreferencedProviders(t *testing.T) {
	gateway, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"disabled": {Name: "disabled", BaseURL: "https://disabled.example"},
			"active":   {Name: "active", BaseURL: "https://active.example"},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {{Provider: "active", Weight: Weight(2)}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	provider, ok := gateway.router.pickPassthroughProvider(CapOpenAICompletions)
	if !ok || provider.BaseURL != "https://active.example" {
		t.Fatalf("pickPassthroughProvider() = (%q, %v), want active provider", provider.BaseURL, ok)
	}
}

func TestPickPassthroughProviderMatchesPathCapability(t *testing.T) {
	providers := map[string]ProviderConfig{
		"openai": {Name: "openai", BaseURL: "https://openai.example", Capabilities: []string{CapOpenAICompletions}},
		"claude": {Name: "claude", BaseURL: "https://claude.example", Capabilities: []string{CapAnthropicMessages}},
	}

	tests := []struct {
		name   string
		models map[string][]ModelTarget
	}{
		{
			name: "catch-all mixes both capabilities",
			models: map[string][]ModelTarget{
				"*": {{Provider: "openai"}, {Provider: "claude"}},
			},
		},
		{
			name: "catch-all lacks anthropic provider",
			models: map[string][]ModelTarget{
				"claude-*": {{Provider: "claude"}},
				"*":        {{Provider: "openai"}},
			},
		},
		{
			name: "no catch-all rule",
			models: map[string][]ModelTarget{
				"claude-*": {{Provider: "claude"}},
				"gpt-*":    {{Provider: "openai"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, router, err := compileModelRouter(providers, tt.models)
			if err != nil {
				t.Fatalf("compileModelRouter() error = %v", err)
			}
			for range 50 {
				if got, ok := router.pickPassthroughProvider(CapAnthropicMessages); !ok || got.Name != "claude" {
					t.Fatalf("anthropic passthrough routed to (%q, %v), want claude", got.Name, ok)
				}
				if got, ok := router.pickPassthroughProvider(CapOpenAICompletions); !ok || got.Name != "openai" {
					t.Fatalf("openai passthrough routed to (%q, %v), want openai", got.Name, ok)
				}
			}
		})
	}
}

func TestModelRouterWeightDistributionByCapability(t *testing.T) {
	gateway, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"heavy": {
				Name:         "heavy",
				BaseURL:      "https://heavy.example",
				Capabilities: []string{CapOpenAICompletions},
			},
			"light": {
				Name:         "light",
				BaseURL:      "https://light.example",
				Capabilities: []string{CapOpenAICompletions},
			},
			"other": {
				Name:         "other",
				BaseURL:      "https://other.example",
				Capabilities: []string{CapAnthropicMessages},
			},
			"standby": {
				Name:         "standby",
				BaseURL:      "https://standby.example",
				Capabilities: []string{CapOpenAICompletions},
			},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "heavy", Weight: Weight(3)},
				{Provider: "light", Weight: Weight(1)},
				{Provider: "other", Weight: Weight(10)},
				{Provider: "standby", Weight: Weight(0)},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	counts := make(map[string]int)
	const iterations = 2000
	for range iterations {
		candidates, _, err := gateway.router.resolveCandidates(CapOpenAICompletions, "gpt-4o")
		if err != nil {
			t.Fatalf("resolveCandidates failed: %v", err)
		}
		counts[candidates[0].provider.Name]++
	}

	if counts["other"] != 0 {
		t.Errorf("provider 'other' was picked %d times, want 0", counts["other"])
	}
	if counts["standby"] != 0 {
		t.Errorf("zero-weight standby provider 'standby' was picked as primary %d times, want 0", counts["standby"])
	}
	// heavy should be ~75% (1500), light should be ~25% (500). Allow safe margin [1200, 1800].
	if counts["heavy"] < 1200 || counts["heavy"] > 1800 {
		t.Errorf("heavy picked %d times, expected roughly ~1500 (75%%)", counts["heavy"])
	}
	if counts["light"] < 200 || counts["light"] > 800 {
		t.Errorf("light picked %d times, expected roughly ~500 (25%%)", counts["light"])
	}
}

func TestCompileModelRouterOrdersTargetsForFailover(t *testing.T) {
	providers := map[string]ProviderConfig{
		"light":     {Name: "light", BaseURL: "https://light.example"},
		"heavy-b":   {Name: "heavy-b", BaseURL: "https://heavy-b.example"},
		"heavy-a":   {Name: "heavy-a", BaseURL: "https://heavy-a.example"},
		"standby-b": {Name: "standby-b", BaseURL: "https://standby-b.example"},
		"standby-a": {Name: "standby-a", BaseURL: "https://standby-a.example"},
		"unused":    {Name: "unused", BaseURL: "https://unused.example"},
	}
	models := map[string][]ModelTarget{
		"*": {
			{Provider: "light", Weight: Weight(1)},
			{Provider: "heavy-b", Weight: Weight(3)},
			{Provider: "heavy-a", Weight: Weight(3)},
			{Provider: "standby-b", Weight: Weight(0)},
			{Provider: "standby-a", Weight: Weight(0)},
		},
	}

	_, router, err := compileModelRouter(providers, models)
	if err != nil {
		t.Fatalf("compileModelRouter() error = %v", err)
	}

	route := router.wildcards[0]
	var targetNames []string
	for _, ct := range route.targets {
		targetNames = append(targetNames, ct.provider.Name)
	}
	wantOrder := []string{"heavy-a", "heavy-b", "light", "standby-a", "standby-b"}
	if strings.Join(targetNames, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("targets = %v, want %v", targetNames, wantOrder)
	}
}

func TestForwardUpstreamUsesSelectedProvider(t *testing.T) {
	var authHeader string
	var customHeader string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		customHeader = r.Header.Get("X-Upstream-Key")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer server.Close()

	provider := ProviderConfig{
		Name:    "upstream",
		BaseURL: server.URL,
		APIKey:  "sk-upstream",
		Headers: map[string]string{"X-Upstream-Key": "provider"},
	}
	base, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("url.Parse() error = %v", err)
	}
	gateway := &Gateway{
		clients: map[string]*http.Client{
			"upstream": server.Client(),
		},
		bases: map[string]*url.URL{server.URL: base},
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", http.NoBody)
	resp, _, err := gateway.forwardUpstream(req, http.NoBody, nil, "test-req", provider)
	if err != nil {
		t.Fatalf("forwardUpstream() error = %v", err)
	}
	defer resp.Body.Close()

	if authHeader != "Bearer sk-upstream" {
		t.Fatalf("Authorization header = %q, want provider API key", authHeader)
	}
	if customHeader != "provider" {
		t.Fatalf("X-Upstream-Key header = %q, want provider header", customHeader)
	}
}

func TestServeAPIHTTPFailoverAllNetworkErrorsReturns502(t *testing.T) {
	// Both servers are closed immediately to produce network connection errors
	serverDead1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL1 := serverDead1.URL
	serverDead1.Close()

	serverDead2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL2 := serverDead2.URL
	serverDead2.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"dead1": {Name: "dead1", BaseURL: deadURL1},
			"dead2": {Name: "dead2", BaseURL: deadURL2},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "dead1"},
				{Provider: "dead2"},
			},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status code = %d, want 502 Bad Gateway", rec.Code)
	}
}

func TestServeAPIHTTPSingleProviderNetworkErrorKeepsUpstreamCause(t *testing.T) {
	serverDead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := serverDead.URL
	serverDead.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"dead": {Name: "dead", BaseURL: deadURL},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(os.Stderr)

	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)

	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status code = %d, want 502 Bad Gateway", rec.Code)
	}
	if !strings.Contains(logBuf.String(), "send upstream request") {
		t.Fatalf("log output missing upstream cause:\n%s", logBuf.String())
	}

	// saveExchange is asynchronous; wait for the worker to flush.
	logs := waitForRequestLogs(t, storage, 1)
	detail, err := storage.RequestDetail(logs[0].ID)
	if err != nil {
		t.Fatalf("RequestDetail() error = %v", err)
	}
	if !strings.Contains(detail.ResponseBody, "send upstream request") {
		t.Errorf("stored response body = %q, want upstream error cause", detail.ResponseBody)
	}

	var errPayload struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(detail.ResponseBody), &errPayload); err != nil {
		t.Fatalf("unmarshal error body %q: %v", detail.ResponseBody, err)
	}
	if !strings.Contains(errPayload.Error.Message, "send upstream request") {
		t.Errorf("error message = %q, want upstream error cause", errPayload.Error.Message)
	}
}

func TestServeAPIHTTPFailoverKeepsMetadataOfReturnedResponse(t *testing.T) {
	server500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failed", http.StatusInternalServerError)
	}))
	defer server500.Close()

	serverDead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := serverDead.URL
	serverDead.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"primary":   {Name: "primary", BaseURL: deadURL},
			"secondary": {Name: "secondary", BaseURL: server500.URL},
			"tertiary":  {Name: "tertiary", BaseURL: deadURL},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "primary"},
				{Provider: "secondary", Weight: Weight(0)},
				{Provider: "tertiary", Weight: Weight(0)},
			},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)

	// Since primary (weight 1) was picked first, failover tries weight-0 standbys secondary (500), then tertiary (network error).
	// The returned response should be secondary's 500.
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status code = %d, want 500", rec.Code)
	}

	logs := waitForRequestLogs(t, storage, 1)
	detail, err := storage.RequestDetail(logs[0].ID)
	if err != nil {
		t.Fatalf("RequestDetail() error = %v", err)
	}
	if detail.Provider != "secondary" {
		t.Errorf("stored provider = %q, want secondary", detail.Provider)
	}
	if detail.StatusCode != http.StatusInternalServerError {
		t.Errorf("stored status code = %d, want 500", detail.StatusCode)
	}
}

func TestServeAPIHTTPFailover500FollowedByNetworkErrorDoesNotPanic(t *testing.T) {
	// One server returns 500, other server produces network error.
	server500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream failed", http.StatusInternalServerError)
	}))
	defer server500.Close()

	serverDead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := serverDead.URL
	serverDead.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"primary": {Name: "primary", BaseURL: server500.URL},
			"dead":    {Name: "dead", BaseURL: deadURL},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "primary", Weight: Weight(5)},
				{Provider: "dead", Weight: Weight(5)},
			},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	// Send multiple requests to ensure both picking orders are tested without panicking.
	for range 10 {
		reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
		req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody))
		rec := httptest.NewRecorder()

		gateway.ServeAPIHTTP(rec, req)

		if rec.Code != http.StatusInternalServerError && rec.Code != http.StatusBadGateway {
			t.Fatalf("status code = %d, want 500 or 502", rec.Code)
		}
	}
}

func TestProviderUsageReports(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "report_test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	p100 := int64(100)
	c50 := int64(50)
	t150 := int64(150)
	ca20 := int64(20)

	// Insert exchange for provider openai
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-1", CreatedAt: time.Now(), Model: "gpt-4o", Provider: "openai", Path: "/chat/completions"},
		ResponseLog{RequestID: "req-1", StatusCode: 200, DurationMS: 120, FromCache: false},
		&UsageLog{RequestID: "req-1", PromptTokens: &p100, CompletionTokens: &c50, TotalTokens: &t150, CachedTokens: &ca20},
	)

	// Insert cached exchange for provider openai
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-2", CreatedAt: time.Now(), Model: "gpt-4o", Provider: "openai", Path: "/chat/completions"},
		ResponseLog{RequestID: "req-2", StatusCode: 200, DurationMS: 5, FromCache: true},
		nil,
	)

	// Insert exchange for provider deepseek
	p200 := int64(200)
	c100 := int64(100)
	t300 := int64(300)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-3", CreatedAt: time.Now(), Model: "deepseek-chat", Provider: "deepseek", Path: "/chat/completions"},
		ResponseLog{RequestID: "req-3", StatusCode: 200, DurationMS: 200, FromCache: false},
		&UsageLog{RequestID: "req-3", PromptTokens: &p200, CompletionTokens: &c100, TotalTokens: &t300},
	)

	reports, err := storage.ProviderUsageReports(7)
	if err != nil {
		t.Fatalf("ProviderUsageReports() error = %v", err)
	}

	if len(reports) != 2 {
		t.Fatalf("len(reports) = %d, want 2", len(reports))
	}

	byProvider := map[string]ProviderUsageReport{}
	for _, r := range reports {
		byProvider[r.Provider] = r
	}

	deepseek, ok := byProvider["deepseek"]
	if !ok || deepseek.TotalTokens != 300 || deepseek.RequestCount != 1 {
		t.Fatalf("deepseek report = %+v", deepseek)
	}

	openai, ok := byProvider["openai"]
	if !ok || openai.TotalTokens != 150 || openai.RequestCount != 2 || openai.CacheHits != 1 || openai.CachedTokens != 20 {
		t.Fatalf("openai report = %+v", openai)
	}

	// Test Gateway HTTP endpoint /__report/providers
	cfg := Config{
		Providers: map[string]ProviderConfig{
			"openai": {Name: "openai", BaseURL: "https://api.openai.com"},
		},
		Storage: StorageConfig{Path: dbPath},
	}
	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/__report/providers?days=7", nil)
	gateway.ServeWebHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status code = %d, want 200", rec.Code)
	}

	var endpointReports []ProviderUsageReport
	if err := json.Unmarshal(rec.Body.Bytes(), &endpointReports); err != nil {
		t.Fatalf("unmarshal error = %v", err)
	}
	if len(endpointReports) != 2 {
		t.Fatalf("endpoint len(reports) = %d, want 2", len(endpointReports))
	}
}

func TestUnlistedPathsReturnNotFound(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()

	gateway, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"primary": {
				Name:         "primary",
				BaseURL:      server.URL,
				Capabilities: []string{CapOpenAICompletions, CapAnthropicMessages},
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	unlisted := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/v1/custom", `{"probe":1}`},
		{http.MethodPost, "/v1/chat/completions", `{"model":"gpt-4o","messages":[]}`},
		{http.MethodPost, "/v1/responses", `{"model":"gpt-4o","input":"hi"}`},
		{http.MethodPost, "/v1/embeddings", `{"model":"text-embedding-3-small","input":"hi"}`},
		{http.MethodPost, "/messages", `{"model":"claude-sonnet-4-6","messages":[]}`},
		{http.MethodGet, "/v1/models", ""},
		{http.MethodGet, "/v1/files", ""},
	}
	for _, tc := range unlisted {
		rec := httptest.NewRecorder()
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		gateway.ServeAPIHTTP(rec, httptest.NewRequest(tc.method, tc.path, body))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream hits = %d, want 0", hits.Load())
	}
}

func TestOpenAIEmbeddingsModelRoutingAndValidation(t *testing.T) {
	var primaryModels, backupModels []string
	var failPrimary atomic.Bool

	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		primaryModels = append(primaryModels, payload.Model)
		if failPrimary.Load() {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":5,"total_tokens":5}}`))
	}))
	defer primary.Close()

	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(body, &payload)
		backupModels = append(backupModels, payload.Model)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"embedding":[0.3,0.4]}]}`))
	}))
	defer backup.Close()

	dbPath := filepath.Join(t.TempDir(), "embeddings.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage failed: %v", err)
	}
	defer storage.Close()

	gateway, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{
			"primary": {Name: "primary", BaseURL: primary.URL, APIKey: "sk-p"},
			"backup":  {Name: "backup", BaseURL: backup.URL, APIKey: "sk-b"},
		},
		ModelRoutes: map[string][]ModelTarget{
			"text-embedding-*": {
				{Provider: "primary", Model: "openai/text-embedding-$1", Weight: Weight(1)},
				{Provider: "backup", Model: "backup-embed-$1", Weight: Weight(0)},
			},
		},
		Cache:   CacheConfig{Enable: true},
		Storage: StorageConfig{Path: dbPath},
	}, storage)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	// 1. Missing model -> 400
	recBad := httptest.NewRecorder()
	gateway.ServeAPIHTTP(recBad, httptest.NewRequest(http.MethodPost, "/embeddings", strings.NewReader(`{"input":"hello"}`)))
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("missing model status = %d, want 400", recBad.Code)
	}

	// 2. Routes via model_routes with rewrite
	reqBody := `{"model":"text-embedding-3-small","input":"hello"}`
	rec := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec, httptest.NewRequest(http.MethodPost, "/embeddings", strings.NewReader(reqBody)))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `[0.1,0.2]`) {
		t.Fatalf("primary embeddings: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(primaryModels) != 1 || primaryModels[0] != "openai/text-embedding-3-small" {
		t.Fatalf("primaryModels = %v, want [openai/text-embedding-3-small]", primaryModels)
	}

	// 3. Failover on 429 (not cached)
	failPrimary.Store(true)
	rec2 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec2, httptest.NewRequest(http.MethodPost, "/embeddings", strings.NewReader(reqBody)))
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `[0.3,0.4]`) {
		t.Fatalf("failover embeddings: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
	if rec2.Header().Get("X-Cache") != "" {
		t.Errorf("X-Cache = %q, want empty", rec2.Header().Get("X-Cache"))
	}
	if len(backupModels) != 1 || backupModels[0] != "backup-embed-3-small" {
		t.Fatalf("backupModels = %v, want [backup-embed-3-small]", backupModels)
	}

	// 4. Not audited in request_logs
	page, err := storage.RequestLogs(1, 10, 0, "", "")
	if err != nil {
		t.Fatalf("RequestLogs failed: %v", err)
	}
	if len(page.Entries) != 0 {
		t.Fatalf("logged entries = %d, want 0", len(page.Entries))
	}
}

// Mid-stream abort: the client cancels before any [DONE] arrives, so the
// response is genuinely truncated and must be logged as 499.
func TestProxyStreamClientCanceledLogs499(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: chunk1\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		// Block until client disconnects
		<-r.Context().Done()
	}))
	defer server.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"upstream": {Name: "upstream", BaseURL: server.URL},
		},
		Storage: StorageConfig{Path: dbPath},
	}
	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody)).WithContext(ctx)

	// Custom response writer that cancels context after first chunk
	cancelAfterFirst := &cancelingResponseWriter{
		ResponseWriter: httptest.NewRecorder(),
		cancel:         cancel,
	}

	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(os.Stderr)

	gateway.ServeAPIHTTP(cancelAfterFirst, req)

	// Wait for worker goroutine to process exchange
	logs := waitForRequestLogs(t, storage, 1)
	if logs[0].StatusCode != 499 {
		t.Fatalf("status code in storage = %d, want 499 (Client Closed Request)", logs[0].StatusCode)
	}
	if !strings.Contains(logBuf.String(), "client canceled stream") {
		t.Fatalf("truncated stream should log 'client canceled stream'; got:\n%s", logBuf.String())
	}
}

func TestProxyStreamClientClosedAfterCompleteLogs200(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":null}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		flusher.Flush()
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
		flusher.Flush()
		// Linger after [DONE] like a real upstream, so the client close wins the
		// race against the upstream EOF.
		<-r.Context().Done()
	}))
	defer server.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"upstream": {Name: "upstream", BaseURL: server.URL},
		},
		Storage: StorageConfig{Path: dbPath},
	}
	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	reqBody := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody)).WithContext(ctx)

	rw := &cancelAfterDoneResponseWriter{
		ResponseWriter: httptest.NewRecorder(),
		cancel:         cancel,
	}

	var logBuf bytes.Buffer
	log.SetOutput(&logBuf)
	defer log.SetOutput(os.Stderr)

	gateway.ServeAPIHTTP(rw, req)

	logs := waitForRequestLogs(t, storage, 1)
	if logs[0].StatusCode != http.StatusOK {
		t.Fatalf("status code in storage = %d, want 200 (complete stream delivered before client closed)", logs[0].StatusCode)
	}
	if strings.Contains(logBuf.String(), "client canceled stream") {
		t.Fatalf("complete stream client close must not log 'client canceled stream'; got:\n%s", logBuf.String())
	}
}

type cancelingResponseWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	called bool
}

func (c *cancelingResponseWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	if !c.called {
		c.called = true
		c.cancel() // cancel client context right after first write
	}
	return n, err
}

func (c *cancelingResponseWriter) Flush() {
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// cancelAfterDoneResponseWriter cancels the client context once the full SSE
// stream (including [DONE]) has been written, simulating an agent that hangs up
// right after receiving a complete response.
type cancelAfterDoneResponseWriter struct {
	http.ResponseWriter
	cancel context.CancelFunc
	buf    bytes.Buffer
	done   bool
}

func (c *cancelAfterDoneResponseWriter) Write(b []byte) (int, error) {
	n, err := c.ResponseWriter.Write(b)
	c.buf.Write(b)
	if !c.done && bytes.Contains(c.buf.Bytes(), []byte("[DONE]")) {
		c.done = true
		c.cancel()
	}
	return n, err
}

func (c *cancelAfterDoneResponseWriter) Flush() {
	if flusher, ok := c.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func TestServeWebPages(t *testing.T) {
	cfg := Config{
		Providers: map[string]ProviderConfig{
			"primary": {Name: "primary", BaseURL: "https://primary.example"},
		},
	}
	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	tests := []struct {
		path         string
		expectedCode int
		contains     string
	}{
		{"/", http.StatusOK, "Overview"},
		{"/overview", http.StatusOK, "Requests Trend"},
		{"/logs", http.StatusOK, "Audit Logs"},
		{"/logs/req-123456", http.StatusOK, "Audit Logs"},
		{"/js/app.js", http.StatusOK, "copyToClipboard"},
		{"/css/app.css", http.StatusOK, "--bg-canvas"},
		{"/libs/alpine.min.js", http.StatusOK, "Alpine"},
		{"/libs/pico.min.css", http.StatusNotFound, ""},
		{"/js/sse.js", http.StatusOK, "assembleSSE"},
		{"/js/logs.js", http.StatusOK, "logsPage"},
		{"/js/nope.js", http.StatusNotFound, ""},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tt.path, nil)
			gateway.ServeWebHTTP(rec, req)

			if rec.Code != tt.expectedCode {
				t.Errorf("%s status code = %d, want %d", tt.path, rec.Code, tt.expectedCode)
			}
			body := rec.Body.String()
			if !strings.Contains(body, tt.contains) {
				t.Errorf("%s body does not contain %q", tt.path, tt.contains)
			}
		})
	}
}

func TestRequestLogsMessagesCount(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test_msg_counts.db")
	storage, err := OpenStorage(StorageConfig{
		Path: dbPath,
	})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	// 1. Chat completion with 4 messages
	reqBody1 := []byte(`{"messages":[{"role":"system","content":"s"},{"role":"user","content":"u1"},{"role":"assistant","content":"a1"},{"role":"user","content":"u2"}]}`)
	respBody1 := []byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-multi", CreatedAt: time.Now(), Model: "gpt-4o", Path: "/chat/completions", RequestBody: reqBody1},
		ResponseLog{RequestID: "req-multi", StatusCode: 200, ResponseBody: respBody1},
		nil,
	)

	// 2. Error response
	reqBody2 := []byte(`{"messages":[{"role":"user","content":"error test"}]}`)
	respBody2 := []byte(`{"error":{"message":"bad request"}}`)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-err", CreatedAt: time.Now(), Model: "gpt-4o", Path: "/chat/completions", RequestBody: reqBody2},
		ResponseLog{RequestID: "req-err", StatusCode: 400, ResponseBody: respBody2},
		nil,
	)

	// 3. Streaming response (SSE)
	reqBody3 := []byte(`{"messages":[{"role":"user","content":"stream test"}]}`)
	respBody3 := []byte("data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-stream", CreatedAt: time.Now(), Model: "gpt-4o", Path: "/chat/completions", RequestBody: reqBody3},
		ResponseLog{RequestID: "req-stream", StatusCode: 200, ResponseBody: respBody3},
		nil,
	)

	// 4. Anthropic request with system prompt + messages, and response with thinking block + text block
	reqBody4 := []byte(`{"system":"you are helpful","messages":[{"role":"user","content":[{"type":"text","text":"hello claude"}]}]}`)
	respBody4 := []byte(`{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"let me think"},{"type":"text","text":"hi human"}]}`)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-anthropic", CreatedAt: time.Now(), Model: "claude-3-5-sonnet", Path: "/v1/messages", RequestBody: reqBody4},
		ResponseLog{RequestID: "req-anthropic", StatusCode: 200, ResponseBody: respBody4},
		nil,
	)

	// 5. Anthropic response where content[0].text is empty string, followed by content[1].text with real content
	reqBody5 := []byte(`{"system":"","messages":[{"role":"user","content":"hello"}]}`) // empty system should not increment count
	respBody5 := []byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":""},{"type":"text","text":"second block text"}]}`)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-empty-fallback", CreatedAt: time.Now(), Model: "claude-3-5-sonnet", Path: "/v1/messages", RequestBody: reqBody5},
		ResponseLog{RequestID: "req-empty-fallback", StatusCode: 200, ResponseBody: respBody5},
		nil,
	)

	// 6. Request with system only (no messages array)
	reqBody6 := []byte(`{"system":"system only instruction"}`)
	respBody6 := []byte(`{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}]}`)
	_ = storage.saveExchangeSync(
		RequestLog{ID: "req-system-only", CreatedAt: time.Now(), Model: "claude-3-5-sonnet", Path: "/v1/messages", RequestBody: reqBody6},
		ResponseLog{RequestID: "req-system-only", StatusCode: 200, ResponseBody: respBody6},
		nil,
	)

	page, err := storage.RequestLogs(1, 10, 0, "", "")
	if err != nil {
		t.Fatalf("RequestLogs() error = %v", err)
	}
	logs := page.Entries

	byID := make(map[string]LogEntry)
	for _, l := range logs {
		byID[l.ID] = l
	}

	// Verify multi-turn request
	l1, ok := byID["req-multi"]
	if !ok {
		t.Fatal("req-multi not found")
	}
	if l1.MessagesCount != 4 {
		t.Errorf("req-multi MessagesCount = %d, want 4", l1.MessagesCount)
	}
	if l1.ResponseMessages != 1 {
		t.Errorf("req-multi ResponseMessages = %d, want 1", l1.ResponseMessages)
	}
	if l1.RequestBodyPreview != "u2" {
		t.Errorf("req-multi RequestBodyPreview = %q, want %q", l1.RequestBodyPreview, "u2")
	}

	// Verify error response
	l2, ok := byID["req-err"]
	if !ok {
		t.Fatal("req-err not found")
	}
	if l2.MessagesCount != 1 {
		t.Errorf("req-err MessagesCount = %d, want 1", l2.MessagesCount)
	}
	if l2.ResponseMessages != 0 {
		t.Errorf("req-err ResponseMessages = %d, want 0", l2.ResponseMessages)
	}
	if l2.RequestBodyPreview != "error test" {
		t.Errorf("req-err RequestBodyPreview = %q, want %q", l2.RequestBodyPreview, "error test")
	}

	// Verify streaming response
	l3, ok := byID["req-stream"]
	if !ok {
		t.Fatal("req-stream not found")
	}
	if l3.MessagesCount != 1 {
		t.Errorf("req-stream MessagesCount = %d, want 1", l3.MessagesCount)
	}
	if l3.ResponseMessages != 1 {
		t.Errorf("req-stream ResponseMessages = %d, want 1", l3.ResponseMessages)
	}

	// Verify Anthropic request & response
	l4, ok := byID["req-anthropic"]
	if !ok {
		t.Fatal("req-anthropic not found")
	}
	if l4.MessagesCount != 2 { // 1 system + 1 user message
		t.Errorf("req-anthropic MessagesCount = %d, want 2", l4.MessagesCount)
	}
	if l4.ResponseMessages != 1 {
		t.Errorf("req-anthropic ResponseMessages = %d, want 1", l4.ResponseMessages)
	}
	if l4.RequestBodyPreview != "hello claude" {
		t.Errorf("req-anthropic RequestBodyPreview = %q, want %q", l4.RequestBodyPreview, "hello claude")
	}

	// Verify empty system does not increment count
	l5, ok := byID["req-empty-fallback"]
	if !ok {
		t.Fatal("req-empty-fallback not found")
	}
	if l5.MessagesCount != 1 { // system is "" so count should be 1 (only user message)
		t.Errorf("req-empty-fallback MessagesCount = %d, want 1", l5.MessagesCount)
	}
	if l5.RequestBodyPreview != "hello" {
		t.Errorf("req-empty-fallback RequestBodyPreview = %q, want %q", l5.RequestBodyPreview, "hello")
	}

	// Verify system-only request
	l6, ok := byID["req-system-only"]
	if !ok {
		t.Fatal("req-system-only not found")
	}
	if l6.MessagesCount != 1 {
		t.Errorf("req-system-only MessagesCount = %d, want 1", l6.MessagesCount)
	}
	if l6.RequestBodyPreview != "system only instruction" {
		t.Errorf("req-system-only RequestBodyPreview = %q, want %q", l6.RequestBodyPreview, "system only instruction")
	}
}

func TestStorageDailyUsage(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "test_daily_usage.db")
	storage, err := OpenStorage(StorageConfig{
		Path: dbPath,
	})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	// Insert direct request
	req1 := RequestLog{
		ID:        "req-direct",
		CreatedAt: time.Now(),
		Model:     "gpt-4o",
	}
	resp1 := ResponseLog{
		RequestID:  "req-direct",
		StatusCode: 200,
		FromCache:  false,
	}
	p10 := int64(10)
	c20 := int64(20)
	t30 := int64(30)
	usage1 := &UsageLog{
		RequestID:        "req-direct",
		PromptTokens:     &p10,
		CompletionTokens: &c20,
		TotalTokens:      &t30,
	}
	if err := storage.saveExchangeSync(req1, resp1, usage1); err != nil {
		t.Fatalf("saveExchangeSync() error = %v", err)
	}

	// Insert cache hit request
	req2 := RequestLog{
		ID:        "req-cached",
		CreatedAt: time.Now(),
		Model:     "gpt-4o",
	}
	resp2 := ResponseLog{
		RequestID:  "req-cached",
		StatusCode: 200,
		FromCache:  true,
	}
	ca30 := int64(30)
	usage2 := &UsageLog{
		RequestID:    "req-cached",
		CachedTokens: &ca30,
		TotalTokens:  &t30,
	}
	if err := storage.saveExchangeSync(req2, resp2, usage2); err != nil {
		t.Fatalf("saveExchangeSync() error = %v", err)
	}

	daily, err := storage.DailyUsage(7)
	if err != nil {
		t.Fatalf("DailyUsage() error = %v", err)
	}
	if len(daily) != 1 {
		t.Fatalf("len(daily) = %d, want 1", len(daily))
	}

	d := daily[0]
	if d.RequestCount != 2 {
		t.Errorf("d.RequestCount = %d, want 2", d.RequestCount)
	}
	if d.CacheHits != 1 {
		t.Errorf("d.CacheHits = %d, want 1", d.CacheHits)
	}
	if d.PromptTokens != 10 {
		t.Errorf("d.PromptTokens = %d, want 10", d.PromptTokens)
	}
	if d.CompletionTokens != 20 {
		t.Errorf("d.CompletionTokens = %d, want 20", d.CompletionTokens)
	}
}

func TestStorageDailyUsageSavedTokens(t *testing.T) {
	storage, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "saved.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	now := time.Now()
	// Original upstream request: prompt 80 (40 upstream-cached) + completion 20 = 100.
	p80, c20, t100, ca40 := int64(80), int64(20), int64(100), int64(40)
	if err := storage.saveExchangeSync(
		RequestLog{ID: "req-orig", CreatedAt: now, Model: "gpt-4o", Path: "/chat/completions"},
		ResponseLog{RequestID: "req-orig", StatusCode: 200},
		&UsageLog{RequestID: "req-orig", PromptTokens: &p80, CompletionTokens: &c20, TotalTokens: &t100, CachedTokens: &ca40},
	); err != nil {
		t.Fatalf("saveExchangeSync(orig): %v", err)
	}

	// Two cache replays of req-orig, no usage of their own.
	for _, id := range []string{"req-hit1", "req-hit2"} {
		if err := storage.saveExchangeSync(
			RequestLog{ID: id, CreatedAt: now, Model: "gpt-4o", Path: "/chat/completions"},
			ResponseLog{RequestID: id, StatusCode: 200, FromCache: true, CacheHitRequestID: "req-orig"},
			nil,
		); err != nil {
			t.Fatalf("saveExchangeSync(%s): %v", id, err)
		}
	}

	daily, err := storage.DailyUsage(7)
	if err != nil {
		t.Fatalf("DailyUsage() error = %v", err)
	}
	if len(daily) != 1 {
		t.Fatalf("len(daily) = %d, want 1", len(daily))
	}
	d := daily[0]
	if d.SavedTokens != 200 {
		t.Errorf("SavedTokens = %d, want 200 (2 replays x 100)", d.SavedTokens)
	}
	if d.CachedTokens != 40 {
		t.Errorf("CachedTokens = %d, want 40 (only the original has usage)", d.CachedTokens)
	}
	if d.CacheHits != 2 {
		t.Errorf("CacheHits = %d, want 2", d.CacheHits)
	}
	if d.TotalTokens != 100 {
		t.Errorf("TotalTokens = %d, want 100 (replays cost 0)", d.TotalTokens)
	}
}

func TestStorageUsageSummarySavedTokens(t *testing.T) {
	storage, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "summary_saved.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	now := time.Now()
	p80, c20, t100, ca40 := int64(80), int64(20), int64(100), int64(40)
	if err := storage.saveExchangeSync(
		RequestLog{ID: "req-orig", CreatedAt: now, Model: "gpt-4o", Path: "/chat/completions"},
		ResponseLog{RequestID: "req-orig", StatusCode: 200},
		&UsageLog{RequestID: "req-orig", PromptTokens: &p80, CompletionTokens: &c20, TotalTokens: &t100, CachedTokens: &ca40},
	); err != nil {
		t.Fatalf("saveExchangeSync(orig): %v", err)
	}
	for _, id := range []string{"req-hit1", "req-hit2"} {
		if err := storage.saveExchangeSync(
			RequestLog{ID: id, CreatedAt: now, Model: "gpt-4o", Path: "/chat/completions"},
			ResponseLog{RequestID: id, StatusCode: 200, FromCache: true, CacheHitRequestID: "req-orig"},
			nil,
		); err != nil {
			t.Fatalf("saveExchangeSync(%s): %v", id, err)
		}
	}

	s, err := storage.UsageSummary(7)
	if err != nil {
		t.Fatalf("UsageSummary() error = %v", err)
	}
	if s.TotalRequests != 3 {
		t.Errorf("TotalRequests = %d, want 3", s.TotalRequests)
	}
	if s.CacheHits != 2 {
		t.Errorf("CacheHits = %d, want 2", s.CacheHits)
	}
	if s.SavedTokens != 200 {
		t.Errorf("SavedTokens = %d, want 200 (2 replays x 100)", s.SavedTokens)
	}
	if s.CachedTokens != 40 {
		t.Errorf("CachedTokens = %d, want 40", s.CachedTokens)
	}
	if s.PromptTokens != 80 {
		t.Errorf("PromptTokens = %d, want 80", s.PromptTokens)
	}
	if s.TotalTokens != 100 {
		t.Errorf("TotalTokens = %d, want 100 (replays cost 0)", s.TotalTokens)
	}
}

func TestStorageUsageSummaryEmptyWindow(t *testing.T) {
	storage, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "empty.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	s, err := storage.UsageSummary(7)
	if err != nil {
		t.Fatalf("UsageSummary() on empty DB error = %v", err)
	}
	if s.TotalRequests != 0 || s.CacheHits != 0 || s.TotalTokens != 0 || s.PromptTokens != 0 || s.CompletionTokens != 0 || s.CachedTokens != 0 || s.SavedTokens != 0 {
		t.Fatalf("UsageSummary() on empty DB = %+v, want all zeros", s)
	}
}

func TestStorageBreakdownHealthAndSavedTokens(t *testing.T) {
	storage, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "breakdown.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	now := time.Now()
	p80, c20, t100 := int64(80), int64(20), int64(100)
	entries := []struct {
		req   RequestLog
		resp  ResponseLog
		usage *UsageLog
	}{
		{
			req:   RequestLog{ID: "r1", CreatedAt: now, Provider: "p1", Model: "gpt-4o", Path: "/chat/completions"},
			resp:  ResponseLog{RequestID: "r1", StatusCode: 200, DurationMS: 100},
			usage: &UsageLog{RequestID: "r1", PromptTokens: &p80, CompletionTokens: &c20, TotalTokens: &t100},
		},
		{
			req:  RequestLog{ID: "r2", CreatedAt: now, Provider: "p1", Model: "gpt-4o", Path: "/chat/completions"},
			resp: ResponseLog{RequestID: "r2", StatusCode: 429, DurationMS: 200},
		},
		{
			req:  RequestLog{ID: "r3", CreatedAt: now, Provider: "p1", Model: "gpt-4o", Path: "/chat/completions"},
			resp: ResponseLog{RequestID: "r3", StatusCode: 499, DurationMS: 300},
		},
		{
			req:  RequestLog{ID: "r4", CreatedAt: now, Provider: "p1", Model: "gpt-4o", Path: "/chat/completions"},
			resp: ResponseLog{RequestID: "r4", StatusCode: 200, DurationMS: 5, FromCache: true, CacheHitRequestID: "r1"},
		},
	}
	for _, e := range entries {
		if err := storage.saveExchangeSync(e.req, e.resp, e.usage); err != nil {
			t.Fatalf("saveExchangeSync(%s): %v", e.req.ID, err)
		}
	}

	providers, err := storage.ProviderUsageReports(7)
	if err != nil {
		t.Fatalf("ProviderUsageReports() error = %v", err)
	}
	if len(providers) != 1 {
		t.Fatalf("len(providers) = %d, want 1", len(providers))
	}
	p := providers[0]
	if p.SavedTokens != 100 || p.ErrorCount != 2 || p.Status429Count != 1 || p.Status499Count != 1 {
		t.Errorf("provider health/saved = %+v, want saved=100 errs=2 (429=1,499=1)", p)
	}
	if p.AvgDurationMS != 200 || p.P50DurationMS != 200 || p.P95DurationMS != 290 {
		t.Errorf("provider latency = avg=%d p50=%d p95=%d, want 200/200/290 (cache excluded, interpolated)", p.AvgDurationMS, p.P50DurationMS, p.P95DurationMS)
	}

	models, err := storage.ModelUsageReports(7)
	if err != nil {
		t.Fatalf("ModelUsageReports() error = %v", err)
	}
	if len(models) != 1 {
		t.Fatalf("len(models) = %d, want 1", len(models))
	}
	m := models[0]
	if m.SavedTokens != 100 || m.ErrorCount != 2 || m.Status429Count != 1 || m.Status499Count != 1 {
		t.Errorf("model health/saved = %+v, want saved=100 errs=2 (429=1,499=1)", m)
	}
	if m.AvgDurationMS != 200 || m.P50DurationMS != 200 || m.P95DurationMS != 290 {
		t.Errorf("model latency = avg=%d p50=%d p95=%d, want 200/200/290 (cache excluded, interpolated)", m.AvgDurationMS, m.P50DurationMS, m.P95DurationMS)
	}
}

func TestServeAPIHTTPFailoverShortCircuitsOnClientContextCanceled(t *testing.T) {
	var cancel context.CancelFunc
	serverPrimary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Cancel client context upon primary receiving the request, simulating client disconnect
		if cancel != nil {
			cancel()
		}
		http.Error(w, "primary failed", http.StatusInternalServerError)
	}))
	defer serverPrimary.Close()

	var secondaryHits int32
	serverSecondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&secondaryHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer serverSecondary.Close()

	dbPath := filepath.Join(t.TempDir(), "test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"primary":   {Name: "primary", BaseURL: serverPrimary.URL},
			"secondary": {Name: "secondary", BaseURL: serverSecondary.URL},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "primary"},
				{Provider: "secondary", Weight: Weight(0)},
			},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	ctx, cancelFn := context.WithCancel(context.Background())
	cancel = cancelFn

	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody)).WithContext(ctx)
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)

	if atomic.LoadInt32(&secondaryHits) > 0 {
		t.Errorf("secondary provider was hit %d times, want 0 when client context is canceled", secondaryHits)
	}
}

func TestV1ChatCompletionsAuditingAndRouting(t *testing.T) {
	var openaiHits int32
	serverOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&openaiHits, 1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-v1",
			"object": "chat.completion",
			"created": 1677652288,
			"model": "gpt-4o",
			"choices": [{"index": 0, "message": {"role": "assistant", "content": "hello"}}],
			"usage": {
				"prompt_tokens": 15,
				"completion_tokens": 25,
				"total_tokens": 40
			}
		}`))
	}))
	defer serverOpenAI.Close()

	var claudeHits int32
	serverClaude := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&claudeHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer serverClaude.Close()

	dbPath := filepath.Join(t.TempDir(), "v1_chat_audit_test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"openai": {
				Name:         "openai",
				BaseURL:      serverOpenAI.URL,
				Capabilities: []string{CapOpenAICompletions},
			},
			"claude": {
				Name:         "claude",
				BaseURL:      serverClaude.URL,
				Capabilities: []string{CapAnthropicMessages},
			},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*": {
				{Provider: "openai"},
				{Provider: "claude"},
			},
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hello"}]}`
	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if atomic.LoadInt32(&openaiHits) != 1 {
		t.Errorf("openai hits = %d, want 1", openaiHits)
	}
	if atomic.LoadInt32(&claudeHits) != 0 {
		t.Errorf("claude hits = %d, want 0", claudeHits)
	}

	// Verify asynchronous audit persistence
	var summary *UsageSummary
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err := storage.UsageSummary(1)
		if err == nil && s != nil && s.TotalTokens > 0 {
			summary = s
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if summary == nil {
		t.Fatal("expected usage summary persisted for /chat/completions")
	}
	if summary.PromptTokens != 15 {
		t.Errorf("prompt tokens = %d, want 15", summary.PromptTokens)
	}
	if summary.CompletionTokens != 25 {
		t.Errorf("completion tokens = %d, want 25", summary.CompletionTokens)
	}
	if summary.TotalTokens != 40 {
		t.Errorf("total tokens = %d, want 40", summary.TotalTokens)
	}

	page, err := storage.RequestLogs(1, 10, 0, "", "")
	if err != nil || len(page.Entries) == 0 {
		t.Fatalf("expected request logs, got err=%v len=%d", err, len(page.Entries))
	}
	logs := page.Entries
	if logs[0].Path != "/chat/completions" {
		t.Errorf("logged path = %q, want /chat/completions", logs[0].Path)
	}
}

func TestGatewayAuthTokenNotLeakedUpstream(t *testing.T) {
	var capturedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()

	cfg := Config{
		Auth: AuthConfig{
			Enable: true,
			Token:  "gateway-secret-token",
		},
		Providers: map[string]ProviderConfig{
			"unauthenticated": {
				Name:    "unauthenticated",
				BaseURL: server.URL,
				APIKey:  "", // Provider has no API key configured
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	// 1. Auditable path (/chat/completions)
	req1 := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[]}`))
	req1.Header.Set("Authorization", "Bearer gateway-secret-token")
	rec1 := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 failed: %d", rec1.Code)
	}
	if capturedAuth != "" {
		t.Errorf("capturedAuth = %q, want empty (gateway auth token must not leak upstream)", capturedAuth)
	}

	// 2. Passthrough path (/models)
	req2 := httptest.NewRequest(http.MethodGet, "/models", nil)
	req2.Header.Set("Authorization", "Bearer gateway-secret-token")
	rec2 := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("req2 failed: %d", rec2.Code)
	}
	if capturedAuth != "" {
		t.Errorf("capturedAuth = %q, want empty (gateway auth token must not leak upstream in passthrough)", capturedAuth)
	}
}

func TestTransparentOpenAIProxyWhenNoAPIKey(t *testing.T) {
	var capturedAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer server.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"direct-openai": {
				Name:         "direct-openai",
				BaseURL:      server.URL,
				APIKey:       "", // BYOK: client supplies their own key
				Capabilities: []string{CapOpenAICompletions},
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(`{"model":"gpt-4o","messages":[]}`))
	req.Header.Set("Authorization", "Bearer client-custom-openai-key")
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed: %d", rec.Code)
	}
	if capturedAuth != "Bearer client-custom-openai-key" {
		t.Errorf("capturedAuth = %q, want 'Bearer client-custom-openai-key'", capturedAuth)
	}
}

func TestGatewayAuthWithAnthropicApiKeyHeader(t *testing.T) {
	var capturedAuth string
	var capturedApiKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedAuth = r.Header.Get("Authorization")
		capturedApiKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	cfg := Config{
		Auth: AuthConfig{
			Enable: true,
			Token:  "gateway-secret-token",
		},
		Providers: map[string]ProviderConfig{
			"claude": {
				Name:         "claude",
				BaseURL:      server.URL,
				APIKey:       "sk-ant-real-upstream-key",
				Capabilities: []string{CapAnthropicMessages},
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	// 1. Success via x-api-key authentication matching gateway token
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[]}`))
	req.Header.Set("x-api-key", "gateway-secret-token")
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if capturedApiKey != "sk-ant-real-upstream-key" {
		t.Errorf("capturedApiKey = %q, want upstream provider key", capturedApiKey)
	}
	if capturedAuth != "" {
		t.Errorf("capturedAuth = %q, want empty (Authorization must be cleared for Anthropic)", capturedAuth)
	}

	// 2. Reject when x-api-key is wrong and Authorization is absent
	reqWrong := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[]}`))
	reqWrong.Header.Set("x-api-key", "wrong-token")
	recWrong := httptest.NewRecorder()

	gateway.ServeAPIHTTP(recWrong, reqWrong)
	if recWrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized, got %d", recWrong.Code)
	}
}

func TestGatewayAuthAnthropicTokenNotLeakedWhenNoAPIKey(t *testing.T) {
	var capturedApiKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedApiKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	cfg := Config{
		Auth: AuthConfig{
			Enable: true,
			Token:  "gateway-secret-token",
		},
		Providers: map[string]ProviderConfig{
			"claude-empty": {
				Name:         "claude-empty",
				BaseURL:      server.URL,
				APIKey:       "", // No key configured
				Capabilities: []string{CapAnthropicMessages},
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[]}`))
	req.Header.Set("x-api-key", "gateway-secret-token")
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if capturedApiKey != "" {
		t.Errorf("capturedApiKey = %q, want empty (gateway token must not leak to upstream)", capturedApiKey)
	}
}

func TestTransparentAnthropicProxyWhenNoAPIKey(t *testing.T) {
	var capturedKey string
	var capturedVersion string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedKey = r.Header.Get("x-api-key")
		capturedVersion = r.Header.Get("anthropic-version")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"ok"}]}`))
	}))
	defer server.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"claude-byok": {
				Name:         "claude-byok",
				BaseURL:      server.URL,
				APIKey:       "",
				Capabilities: []string{CapAnthropicMessages},
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-3-5-sonnet","messages":[]}`))
	req.Header.Set("x-api-key", "sk-ant-client-custom-key")
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()

	gateway.ServeAPIHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("request failed: %d", rec.Code)
	}
	if capturedKey != "sk-ant-client-custom-key" {
		t.Errorf("capturedKey = %q, want 'sk-ant-client-custom-key'", capturedKey)
	}
	if capturedVersion != "2023-06-01" {
		t.Errorf("capturedVersion = %q, want '2023-06-01'", capturedVersion)
	}
}

func TestStreamingProxyDoesNotCacheWhenExceedingMaxBodyBytes(t *testing.T) {
	var upstreamHits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamHits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		chunks := []string{
			"data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n",
			"data: {\"choices\":[{\"delta\":{\"content\":\" world!\"}}]}\n\n",
			"data: [DONE]\n\n",
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	dbPath := filepath.Join(t.TempDir(), "stream_limit_test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage failed: %v", err)
	}
	defer storage.Close()

	// MaxBodyBytes = 30 is smaller than the full stream (~100 bytes)
	cfg := Config{
		Providers: map[string]ProviderConfig{
			"openai": {
				Name:         "openai",
				BaseURL:      server.URL,
				Capabilities: []string{CapOpenAICompletions},
			},
		},
		Cache: CacheConfig{
			Enable:       true,
			MaxBodyBytes: 30,
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`

	// 1. First streaming request
	req1 := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body))
	rec1 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 failed: %d", rec1.Code)
	}
	if !strings.Contains(rec1.Body.String(), "world!") {
		t.Errorf("client must receive full forwarded stream, got: %s", rec1.Body.String())
	}

	// Wait for worker goroutine to process exchange
	waitForRequestLogs(t, storage, 1)

	// 2. Second request should NOT hit cache because response exceeded MaxBodyBytes
	req2 := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body))
	rec2 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("req2 failed: %d", rec2.Code)
	}
	if rec2.Header().Get("X-Cache") == "HIT" {
		t.Error("expected cache miss when stream response exceeds MaxBodyBytes, but got X-Cache: HIT")
	}
	if atomic.LoadInt32(&upstreamHits) != 2 {
		t.Errorf("upstreamHits = %d, want 2 (stream must not be cached)", upstreamHits)
	}
}

func TestIncompleteStreamNotCached(t *testing.T) {
	var upstreamHits int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&upstreamHits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)

		// Upstream stream ends cleanly with EOF but WITHOUT the terminal [DONE] marker!
		chunks := []string{
			"data: {\"choices\":[{\"delta\":{\"content\":\"hello truncated\"}}]}\n\n",
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, c)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer server.Close()

	dbPath := filepath.Join(t.TempDir(), "incomplete_stream_test.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage failed: %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"openai": {
				Name:         "openai",
				BaseURL:      server.URL,
				Capabilities: []string{CapOpenAICompletions},
			},
		},
		Cache: CacheConfig{
			Enable: true,
		},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway failed: %v", err)
	}

	body := `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`

	// 1. First streaming request
	req1 := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body))
	rec1 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec1, req1)

	if rec1.Code != http.StatusOK {
		t.Fatalf("req1 failed: %d", rec1.Code)
	}

	// Wait for worker goroutine to process exchange
	waitForRequestLogs(t, storage, 1)

	// 2. Second request: incomplete stream must NOT hit cache!
	req2 := httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(body))
	rec2 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec2, req2)

	if rec2.Code != http.StatusOK {
		t.Fatalf("req2 failed: %d", rec2.Code)
	}
	if rec2.Header().Get("X-Cache") == "HIT" {
		t.Error("expected cache miss for incomplete stream, but got X-Cache: HIT")
	}
	if atomic.LoadInt32(&upstreamHits) != 2 {
		t.Errorf("upstreamHits = %d, want 2 (incomplete stream must not be cached)", upstreamHits)
	}
}

func waitForRequestLogs(t testing.TB, storage *Storage, minCount int) []LogEntry {
	t.Helper()
	if minCount <= 0 {
		minCount = 1
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		page, err := storage.RequestLogs(1, 100, 0, "", "")
		if err == nil && len(page.Entries) >= minCount {
			return page.Entries
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for at least %d request log(s)", minCount)
	return nil
}

func TestModelRoutingSpecificityWildcardRewriteAndZeroWeightFailover(t *testing.T) {
	var (
		deepseekModels   []string
		openrouterModels []string
		openaiModels     []string
		failDeepSeek     atomic.Bool
	)

	readModel := func(r *http.Request) string {
		b, _ := io.ReadAll(r.Body)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.Unmarshal(b, &payload)
		return payload.Model
	}

	serverDeepSeek := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := readModel(r)
		deepseekModels = append(deepseekModels, m)
		if failDeepSeek.Load() {
			http.Error(w, "rate limited", http.StatusTooManyRequests)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"from deepseek"}}]}`)
	}))
	defer serverDeepSeek.Close()

	serverOpenRouter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := readModel(r)
		openrouterModels = append(openrouterModels, m)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"from openrouter"}}]}`)
	}))
	defer serverOpenRouter.Close()

	serverOpenAI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := readModel(r)
		openaiModels = append(openaiModels, m)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"from openai"}}]}`)
	}))
	defer serverOpenAI.Close()

	dbPath := filepath.Join(t.TempDir(), "model_routing.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	defer storage.Close()

	cfg := Config{
		Providers: map[string]ProviderConfig{
			"deepseek":   {BaseURL: serverDeepSeek.URL},
			"openrouter": {BaseURL: serverOpenRouter.URL},
			"openai":     {BaseURL: serverOpenAI.URL},
		},
		ModelRoutes: map[string][]ModelTarget{
			// Exact match beats "gpt-*" (and $0 expands to full requested model)
			"gpt-4o-mini": {
				{Provider: "openrouter", Model: "openai/$0-special"},
			},
			// $1 capture rewrite
			"gpt-*": {
				{Provider: "openrouter", Model: "openai/gpt-$1"},
			},
			// Multi-wildcard $1/$2 capture rewrite
			"qwen-*-*": {
				{Provider: "openrouter", Model: "qwen/${1}:${2}"},
			},
			// Multi-wildcard specificity: "claude-*haiku*" (12 literals) beats "claude-*" (7 literals)
			"claude-*haiku*": {
				{Provider: "deepseek", Model: "deepseek-chat"},
			},
			"claude-*": {
				{Provider: "deepseek", Model: "deepseek-reasoner"},
			},
			// Virtual alias with weight=0 cold-standby failover + per-hop model rewrite
			"coding": {
				{Provider: "deepseek", Model: "deepseek-chat"},
				{Provider: "openrouter", Model: "deepseek/deepseek-chat", Weight: Weight(0)},
			},
			"o3": {
				{Provider: "openai"},
			},
		},
		Cache:   CacheConfig{Enable: false},
		Storage: StorageConfig{Path: dbPath},
	}

	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	send := func(urlPath, model string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, model)
		req := httptest.NewRequest(http.MethodPost, urlPath, strings.NewReader(body))
		rec := httptest.NewRecorder()
		gateway.ServeAPIHTTP(rec, req)
		return rec
	}

	// 1. Exact match beats wildcard "gpt-*" and expands $0
	if rec := send("/chat/completions", "gpt-4o-mini"); rec.Code != http.StatusOK {
		t.Fatalf("exact match status = %d", rec.Code)
	}
	// 2. Wildcard "gpt-*" captures "4.1" into $1 -> "openai/gpt-4.1"
	if rec := send("/chat/completions", "gpt-4.1"); rec.Code != http.StatusOK {
		t.Fatalf("wildcard capture status = %d", rec.Code)
	}
	// 2b. Multi-wildcard "qwen-*-*" captures $1="coder" and $2="32b" -> "qwen/coder:32b"
	if rec := send("/chat/completions", "qwen-coder-32b"); rec.Code != http.StatusOK {
		t.Fatalf("multi-wildcard capture status = %d", rec.Code)
	}
	wantOR := []string{"openai/gpt-4o-mini-special", "openai/gpt-4.1", "qwen/coder:32b"}
	if strings.Join(openrouterModels, ",") != strings.Join(wantOR, ",") {
		t.Fatalf("openrouterModels = %v, want %v", openrouterModels, wantOR)
	}

	// 3. Specificity: "claude-*haiku*" beats "claude-*"
	if rec := send("/chat/completions", "claude-haiku-4-5-20251001"); rec.Code != http.StatusOK {
		t.Fatalf("haiku status = %d", rec.Code)
	}
	if rec := send("/chat/completions", "claude-sonnet-4-6"); rec.Code != http.StatusOK {
		t.Fatalf("sonnet status = %d", rec.Code)
	}
	wantDS := []string{"deepseek-chat", "deepseek-reasoner"}
	if strings.Join(deepseekModels, ",") != strings.Join(wantDS, ",") {
		t.Fatalf("deepseekModels = %v, want %v", deepseekModels, wantDS)
	}

	// 4. weight=0 target receives 0 traffic while primary succeeds, then takes over with its own model rewrite on 429
	openrouterModels = nil
	deepseekModels = nil
	if rec := send("/chat/completions", "coding"); rec.Code != http.StatusOK {
		t.Fatalf("coding primary status = %d", rec.Code)
	}
	if len(openrouterModels) != 0 || strings.Join(deepseekModels, ",") != "deepseek-chat" {
		t.Fatalf("unexpected primary routing: deepseek=%v openrouter=%v", deepseekModels, openrouterModels)
	}

	failDeepSeek.Store(true)
	rec := send("/chat/completions", "coding")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "from openrouter") {
		t.Fatalf("coding standby failover failed: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Join(openrouterModels, ",") != "deepseek/deepseek-chat" {
		t.Fatalf("standby failover model rewrite = %v, want [deepseek/deepseek-chat]", openrouterModels)
	}

	// 5. Request for unconfigured model (without "*" catch-all) returns 400 Bad Request
	recUnknown := send("/chat/completions", "unconfigured-model")
	if recUnknown.Code != http.StatusBadRequest || !strings.Contains(recUnknown.Body.String(), `no route configured for model "unconfigured-model"`) {
		t.Fatalf("unconfigured model: code=%d body=%q, want 400", recUnknown.Code, recUnknown.Body.String())
	}
}

func TestDashboardConfigPageAndReport(t *testing.T) {
	cfg := Config{
		Listen:          ":8080",
		DashboardListen: "localhost:8081",
		Verbose:         true,
		Auth: AuthConfig{
			Enable:   true,
			User:     "admin",
			Password: "super-secret-password",
			Token:    "gw-token-super-secret-9999",
		},
		Providers: map[string]ProviderConfig{
			"openai": {
				Name:    "openai",
				BaseURL: "https://api.openai.com/v1",
				APIKey:  "sk-openai-live-secret-1234",
				Proxy:   "http://proxyuser:proxypass-secret@127.0.0.1:7890",
				Headers: map[string]string{
					"X-Custom-Header": "visible-value",
					"X-Api-Key":       "header-secret-value-5678",
				},
			},
			"local": {
				Name:         "local",
				BaseURL:      "http://127.0.0.1:11434/v1",
				Timeout:      Timeout(0),
				Capabilities: []string{CapOpenAICompletions, CapAnthropicMessages},
			},
		},
		ModelRoutes: map[string][]ModelTarget{
			"*":       {{Provider: "local"}},
			"gpt-*":   {{Provider: "openai", Weight: Weight(5)}, {Provider: "local", Weight: Weight(0)}},
			"gpt-4o":  {{Provider: "openai"}},
			"gpt-4-*": {{Provider: "openai", Model: "openai/$0"}},
		},
		Storage: StorageConfig{Path: "./data/menshen.db", RetentionDays: 90},
		Cache:   CacheConfig{Enable: true, MaxBodyBytes: 5 << 20, MaxAge: Duration(3600 * time.Second)},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	// 1. Unauthenticated requests to /config and /__report/config are rejected
	for _, p := range []string{"/config", "/__report/config"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		gateway.ServeWebHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without auth: status = %d, want 401", p, rec.Code)
		}
	}

	// 2. Authenticated GET /config serves the HTML page
	pageReq := httptest.NewRequest(http.MethodGet, "/config", nil)
	pageReq.SetBasicAuth("admin", "super-secret-password")
	pageRec := httptest.NewRecorder()
	gateway.ServeWebHTTP(pageRec, pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /config status = %d, want 200", pageRec.Code)
	}
	if !strings.Contains(pageRec.Body.String(), "<title>Config | menshen</title>") {
		t.Fatalf("GET /config unexpected HTML body")
	}

	// 3. Authenticated GET /__report/config returns sanitized effective config
	apiReq := httptest.NewRequest(http.MethodGet, "/__report/config", nil)
	apiReq.SetBasicAuth("admin", "super-secret-password")
	apiRec := httptest.NewRecorder()
	gateway.ServeWebHTTP(apiRec, apiReq)
	if apiRec.Code != http.StatusOK {
		t.Fatalf("GET /__report/config status = %d, want 200", apiRec.Code)
	}
	if got := apiRec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}

	rawBody := apiRec.Body.String()
	for _, secret := range []string{
		"super-secret-password",
		"gw-token-super-secret-9999",
		"sk-openai-live-secret-1234",
		"proxypass-secret",
		"header-secret-value-5678",
	} {
		if strings.Contains(rawBody, secret) {
			t.Fatalf("GET /__report/config leaked secret %q in response", secret)
		}
	}

	var view EffectiveConfigView
	if err := json.Unmarshal(apiRec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode config view: %v", err)
	}

	if view.Listen != ":8080" || view.DashboardListen != "localhost:8081" || !view.Verbose {
		t.Fatalf("unexpected top-level view: %+v", view)
	}
	if view.Auth.Password != "********" || view.Auth.Token != "gw-...9999" {
		t.Fatalf("unexpected masked auth: %+v", view.Auth)
	}
	if len(view.Providers) != 2 {
		t.Fatalf("len(providers) = %d, want 2", len(view.Providers))
	}
	// Providers are sorted alphabetically: local, openai
	if view.Providers[0].Name != "local" || view.Providers[0].TimeoutSeconds != 0 || view.Providers[0].HasAPIKey {
		t.Fatalf("unexpected local provider view: %+v", view.Providers[0])
	}
	openai := view.Providers[1]
	if openai.Name != "openai" || openai.TimeoutSeconds != 300 || !openai.HasAPIKey || openai.APIKey != "sk-...1234" {
		t.Fatalf("unexpected openai provider view: %+v", openai)
	}
	if openai.Headers["X-Custom-Header"] != "visible-value" || openai.Headers["X-Api-Key"] != "hea...5678" {
		t.Fatalf("unexpected openai headers: %+v", openai.Headers)
	}

	// Model routes are ordered by precedence: exact ("gpt-4o") -> longest wildcard ("gpt-4-*", "gpt-*") -> "*"
	wantOrder := []string{"gpt-4o", "gpt-4-*", "gpt-*", "*"}
	if len(view.ModelRoutes) != len(wantOrder) {
		t.Fatalf("len(model_routes) = %d, want %d", len(view.ModelRoutes), len(wantOrder))
	}
	for i, want := range wantOrder {
		if view.ModelRoutes[i].Pattern != want {
			t.Fatalf("model_routes[%d].pattern = %q, want %q", i, view.ModelRoutes[i].Pattern, want)
		}
	}
	if view.ModelRoutes[0].Targets[0].Weight != 1 {
		t.Fatalf("default target weight = %d, want 1", view.ModelRoutes[0].Targets[0].Weight)
	}
	if view.ModelRoutes[2].Targets[1].Weight != 0 {
		t.Fatalf("standby target weight = %d, want 0", view.ModelRoutes[2].Targets[1].Weight)
	}
	if !strings.Contains(view.TOML, "dashboard_listen") || !strings.Contains(view.TOML, "[providers.openai]") {
		t.Fatalf("unexpected effective TOML:\n%s", view.TOML)
	}
}

func TestDashboardRouteTesterPageAndReport(t *testing.T) {
	cfg := Config{
		Listen:          ":8080",
		DashboardListen: "localhost:8081",
		Providers: map[string]ProviderConfig{
			"openai": {
				Name:         "openai",
				BaseURL:      "https://api.openai.com/v1",
				Capabilities: []string{CapOpenAICompletions},
			},
			"openrouter": {
				Name:         "openrouter",
				BaseURL:      "https://openrouter.ai/api/v1",
				Capabilities: []string{CapOpenAICompletions, CapAnthropicMessages},
			},
		},
		ModelRoutes: map[string][]ModelTarget{
			"gpt-*": {
				{Provider: "openai", Weight: Weight(8)},
				{Provider: "openrouter", Model: "openai/gpt-$1", Weight: Weight(2)},
			},
			"coding": {
				{Provider: "openai", Model: "gpt-4o", Weight: Weight(1)},
				{Provider: "openrouter", Model: "openai/gpt-4o", Weight: Weight(0)},
			},
		},
	}

	gateway, err := NewGateway(cfg, nil)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}
	gateway.SetVersion("v1.2.3")

	// 1. All dashboard pages render the configured version in footer
	for _, p := range []string{"/", "/sessions", "/logs", "/routes", "/config"} {
		rec := httptest.NewRecorder()
		gateway.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: code=%d, want 200", p, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, "v1.2.3") || strings.Contains(body, "{{VERSION}}") {
			t.Fatalf("GET %s: version not rendered in footer", p)
		}
		if strings.Contains(body, "{{NAV}}") || strings.Contains(body, "{{FOOTER}}") || strings.Contains(body, "{{ACTIVE:") {
			t.Fatalf("GET %s: shared nav/footer partials not injected", p)
		}
		if n := strings.Count(body, "nav-link active"); n != 1 {
			t.Fatalf("GET %s: active nav links = %d, want 1", p, n)
		}
	}

	pageRec := httptest.NewRecorder()
	gateway.ServeWebHTTP(pageRec, httptest.NewRequest(http.MethodGet, "/routes", nil))
	if pageRec.Code != http.StatusOK || !strings.Contains(pageRec.Body.String(), "<title>Route Tester | menshen</title>") {
		t.Fatalf("GET /routes: code=%d", pageRec.Code)
	}

	query := func(rawQuery string) RouteSimulation {
		t.Helper()
		rec := httptest.NewRecorder()
		gateway.ServeWebHTTP(rec, httptest.NewRequest(http.MethodGet, "/__report/route-test?"+rawQuery, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /__report/route-test?%s status = %d, want 200", rawQuery, rec.Code)
		}
		var sim RouteSimulation
		if err := json.Unmarshal(rec.Body.Bytes(), &sim); err != nil {
			t.Fatalf("unmarshal simulation: %v", err)
		}
		return sim
	}

	// 2. Wildcard match with $1 capture and 80/20 weighted split
	sim := query("model=gpt-4o-mini&path=/chat/completions")
	if !sim.Matched || sim.MatchType != "wildcard" || sim.MatchedPattern != "gpt-*" || !sim.FailoverEnabled {
		t.Fatalf("unexpected wildcard sim: %+v", sim)
	}
	if len(sim.Captures) != 1 || sim.Captures["$1"] != "4o-mini" {
		t.Fatalf("unexpected captures: %+v", sim.Captures)
	}
	if len(sim.Targets) != 2 || sim.Targets[0].PrimaryChance != 80 || sim.Targets[1].PrimaryChance != 20 || sim.Targets[1].EffectiveModel != "openai/gpt-4o-mini" {
		t.Fatalf("unexpected wildcard targets: %+v", sim.Targets)
	}

	// 3. Anthropic endpoint skips OpenAI-only primary and routes to capable target
	simAnthropic := query("model=gpt-4o&path=/v1/messages")
	if !simAnthropic.Matched || simAnthropic.Capability != CapAnthropicMessages {
		t.Fatalf("unexpected anthropic sim: %+v", simAnthropic)
	}
	if simAnthropic.Targets[0].Role != "skipped" || simAnthropic.Targets[1].Role != "primary" || simAnthropic.Targets[1].PrimaryChance != 100 {
		t.Fatalf("unexpected anthropic target roles: %+v", simAnthropic.Targets)
	}

	// 4. Exact match with standby (weight = 0)
	simExact := query("model=coding&path=/chat/completions")
	if !simExact.Matched || simExact.MatchType != "exact" || simExact.Targets[0].Role != "primary" || simExact.Targets[1].Role != "standby" {
		t.Fatalf("unexpected exact sim: %+v", simExact)
	}

	// 5. Unmatched model returns status_code 400
	simMissing := query("model=unknown-model&path=/chat/completions")
	if simMissing.Matched || simMissing.StatusCode != http.StatusBadRequest || !strings.Contains(simMissing.Error, "no route configured") {
		t.Fatalf("unexpected missing sim: %+v", simMissing)
	}

	// 6. Unsupported endpoint returns status_code 404
	simUnsupported := query("model=gpt-4o&path=/v1/chat/completions")
	if simUnsupported.Matched || simUnsupported.StatusCode != http.StatusNotFound || !strings.Contains(simUnsupported.Error, "unsupported endpoint") {
		t.Fatalf("unexpected unsupported endpoint sim: %+v", simUnsupported)
	}

}

func TestVerboseLogsRequestAndResponseBodies(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"passthrough_ok":true}`))
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"primary overloaded"}`))
	}))
	defer primary.Close()

	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","choices":[{"message":{"role":"assistant","content":"hello from backup"}}],"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7}}`))
	}))
	defer secondary.Close()

	storage, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "verbose.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	gateway, err := NewGateway(Config{
		Verbose: true,
		Providers: map[string]ProviderConfig{
			"primary":   {Name: "primary", BaseURL: primary.URL, APIKey: "sk-primary-secret-1234", Headers: map[string]string{"X-Test-Header": "trace-1"}, Capabilities: []string{CapOpenAICompletions, CapAnthropicMessages}},
			"secondary": {Name: "secondary", BaseURL: secondary.URL, APIKey: "sk-backup-secret-5678"},
		},
		ModelRoutes: map[string][]ModelTarget{
			"gpt-4o": {
				{Provider: "primary", Weight: Weight(1)},
				{Provider: "secondary", Model: "backup-gpt-4o", Weight: Weight(0)},
			},
			"cached-model": {
				{Provider: "secondary", Weight: Weight(1)},
			},
			// Catch-all keeps the passthrough pool deterministic (primary only).
			"*": {
				{Provider: "primary", Weight: Weight(1)},
			},
		},
		Cache: CacheConfig{Enable: true, MaxBodyBytes: 1 << 20},
	}, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	var logBuf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	// 1. Failover request: primary returns 500, secondary returns 200
	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"ping-verbose"}]}`
	rec := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec, httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(reqBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("failover status = %d, want 200", rec.Code)
	}
	waitForRequestLogs(t, storage, 1)

	// 2. Normal request followed by cache hit
	cacheReqBody := `{"model":"cached-model","messages":[{"role":"user","content":"cache-me"}]}`
	recMiss := httptest.NewRecorder()
	gateway.ServeAPIHTTP(recMiss, httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(cacheReqBody)))
	if recMiss.Code != http.StatusOK {
		t.Fatalf("cache miss status = %d, want 200", recMiss.Code)
	}
	waitForRequestLogs(t, storage, 2)

	recHit := httptest.NewRecorder()
	gateway.ServeAPIHTTP(recHit, httptest.NewRequest(http.MethodPost, "/chat/completions", strings.NewReader(cacheReqBody)))
	if recHit.Code != http.StatusOK || recHit.Header().Get("X-Cache") != "HIT" {
		t.Fatalf("cache hit: code=%d X-Cache=%q", recHit.Code, recHit.Header().Get("X-Cache"))
	}

	// 3. Passthrough request (allowlisted non-audited path)
	rec3 := httptest.NewRecorder()
	gateway.ServeAPIHTTP(rec3, httptest.NewRequest(http.MethodGet, "/models", nil))
	if rec3.Code != http.StatusOK {
		t.Fatalf("passthrough status = %d, want 200", rec3.Code)
	}

	logs := logBuf.String()
	reqURLIdx := strings.Index(logs, `[DEBUG]`)
	primaryReqLine := `Upstream Request: POST ` + primary.URL + `/chat/completions headers=`
	primaryBodyLine := `Request Body: {"model":"gpt-4o","messages":[{"role":"user","content":"ping-verbose"}]}`
	if reqURLIdx < 0 || strings.Index(logs, primaryReqLine) > strings.Index(logs, primaryBodyLine) {
		t.Fatalf("expected Upstream Request URL+headers to be logged before Request Body\nfull logs:\n%s", logs)
	}

	for _, want := range []string{
		`[DEBUG]`,
		primaryReqLine,
		`"Authorization":"Bearer sk-...1234"`,
		`"X-Test-Header":"trace-1"`,
		primaryBodyLine,
		`Upstream Response: 500 ` + primary.URL + `/chat/completions headers=`,
		`Upstream Request: POST ` + secondary.URL + `/chat/completions headers=`,
		`"Authorization":"Bearer sk-...5678"`,
		`"model":"backup-gpt-4o"`,
		`Upstream Response: 200 ` + secondary.URL + `/chat/completions headers=`,
		`Upstream Error Body: {"error":"primary overloaded"}`,
		`Response Body: {"id":"chatcmpl-1"`,
		`Cached Response Body: {"id":"chatcmpl-1"`,
		`[DEBUG] [passthrough] [primary] Upstream Request: GET ` + primary.URL + `/models headers=`,
		`[DEBUG] [passthrough] [primary] Upstream Response: 200 ` + primary.URL + `/models headers=`,
		`[DEBUG] [passthrough] [primary] Response Body: {"passthrough_ok":true}`,
	} {
		if !strings.Contains(logs, want) {
			t.Fatalf("verbose log missing %q\nfull logs:\n%s", want, logs)
		}
	}
	for _, secret := range []string{"sk-primary-secret-1234", "sk-backup-secret-5678"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("verbose log leaked secret %q", secret)
		}
	}
}

func TestGetDaysClamp(t *testing.T) {
	g := &Gateway{}
	tests := []struct {
		query string
		want  int
	}{
		{"", 14},
		{"days=7", 7},
		{"days=365", 365},
		{"days=366", 14},
		{"days=999999", 14},
		{"days=0", 14},
		{"days=-3", 14},
		{"days=abc", 14},
	}
	for _, tt := range tests {
		r := httptest.NewRequest(http.MethodGet, "/__report/summary?"+tt.query, nil)
		if got := g.getDays(r); got != tt.want {
			t.Errorf("getDays(%q) = %d, want %d", tt.query, got, tt.want)
		}
	}
}
