package menshen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jiacai2050/menshen/internal/agy"
)

func agyTestGateway(t *testing.T, authEnable bool, token string) (*Gateway, *Storage) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "agy.db")
	storage, err := OpenStorage(StorageConfig{Path: dbPath})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = storage.Close() })
	cfg := Config{
		Providers: map[string]ProviderConfig{"p": {Name: "p", BaseURL: "https://p.example"}},
		Storage:   StorageConfig{Path: dbPath},
		Auth:      AuthConfig{Enable: authEnable, Token: token},
	}
	gateway, err := NewGateway(cfg, storage)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}
	return gateway, storage
}

func agyPayload(id, session string) agy.Payload {
	return agy.Payload{
		ID:           id,
		Source:       "antigravity",
		SessionID:    session,
		Model:        "gemini-helium-medium",
		Provider:     "antigravity",
		Path:         "/antigravity/transcript",
		CreatedAt:    time.Now().UTC().Format(time.RFC3339),
		StatusCode:   200,
		RequestBody:  json.RawMessage(`{"model":"gemini-helium-medium","messages":[{"role":"user","content":"hi"}]}`),
		ResponseBody: json.RawMessage(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`),
		Usage:        &agy.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 40},
	}
}

func postAgy(g *Gateway, p agy.Payload, token string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(p)
	req := httptest.NewRequest(http.MethodPost, "/__ingest/agy", bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	g.ServeAPIHTTP(rec, req)
	return rec
}

func TestAgyIngestIdempotentAndSessionGrouping(t *testing.T) {
	g, storage := agyTestGateway(t, false, "")

	rec := postAgy(g, agyPayload("agy-conv-1", "conv"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("first ingest status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]bool
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp["ingested"] || resp["duplicate"] {
		t.Fatalf("first ingest resp = %v, want ingested=true duplicate=false", resp)
	}

	// Same id again -> duplicate, no second row.
	rec = postAgy(g, agyPayload("agy-conv-1", "conv"), "")
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["ingested"] || !resp["duplicate"] {
		t.Fatalf("repeat ingest resp = %v, want ingested=false duplicate=true", resp)
	}

	// Second turn, same session -> grouped.
	postAgy(g, agyPayload("agy-conv-3", "conv"), "")

	var requests, turns int
	if err := storage.db.QueryRow(`SELECT COUNT(*) FROM request_logs`).Scan(&requests); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("request_logs count = %d, want 2 (idempotent)", requests)
	}
	if err := storage.db.QueryRow(`SELECT COUNT(*) FROM session_turns WHERE session_id = 'conv'`).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if turns != 2 {
		t.Fatalf("session 'conv' turns = %d, want 2 (explicit grouping)", turns)
	}

	var prompt, cached int64
	if err := storage.db.QueryRow(`SELECT prompt_tokens, cached_tokens FROM usage_logs WHERE request_id = 'agy-conv-1'`).Scan(&prompt, &cached); err != nil {
		t.Fatal(err)
	}
	if prompt != 100 || cached != 40 {
		t.Fatalf("usage prompt=%d cached=%d, want 100/40", prompt, cached)
	}
}

func TestAgyIngestConcurrentDuplicate(t *testing.T) {
	g, storage := agyTestGateway(t, false, "")
	p := agyPayload("agy-race-1", "conv")

	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for range 20 {
		wg.Go(func() {
			rec := postAgy(g, p, "")
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("concurrent ingest status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}

	var n int
	if err := storage.db.QueryRow(`SELECT COUNT(*) FROM request_logs`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("request_logs count = %d, want 1 (atomic dedup under concurrency)", n)
	}
}

func TestAgyIngestAuth(t *testing.T) {
	g, _ := agyTestGateway(t, true, "secret")

	if rec := postAgy(g, agyPayload("agy-x-1", "conv"), ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token status = %d, want 401", rec.Code)
	}
	if rec := postAgy(g, agyPayload("agy-x-1", "conv"), "secret"); rec.Code != http.StatusOK {
		t.Fatalf("valid token status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestAgyIngestValidation(t *testing.T) {
	g, _ := agyTestGateway(t, false, "")

	bad := agyPayload("", "conv") // missing id
	if rec := postAgy(g, bad, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing id status = %d, want 400", rec.Code)
	}

	bad = agyPayload("agy-y-1", "conv")
	bad.CreatedAt = "not-a-time"
	if rec := postAgy(g, bad, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad created_at status = %d, want 400", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/__ingest/agy", nil)
	rec := httptest.NewRecorder()
	g.ServeAPIHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET status = %d, want 405", rec.Code)
	}
}
