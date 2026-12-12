package menshen

import (
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func seedLog(t *testing.T, s *Storage, id, model, provider, path string, status int) {
	t.Helper()
	err := s.saveExchangeSync(
		RequestLog{ID: id, CreatedAt: time.Now(), Model: model, Provider: provider, Path: path},
		ResponseLog{RequestID: id, StatusCode: status, DurationMS: 10},
		nil,
	)
	if err != nil {
		t.Fatalf("saveExchangeSync(%s) error = %v", id, err)
	}
}

func TestRequestLogsPaginationAndFilters(t *testing.T) {
	s, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "pages.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	seedLog(t, s, "req-1", "gpt-4o", "openai", "/v1/chat/completions", 200)
	seedLog(t, s, "req-2", "gpt-4o-mini", "openai", "/v1/chat/completions", 500)
	seedLog(t, s, "req-3", "claude-sonnet-4-6", "claude", "/v1/messages", 200)
	seedLog(t, s, "req-4", "deepseek-chat", "deepseek", "/v1/chat/completions", 429)
	seedLog(t, s, "req-5", "gpt-4o", "openai", "/v1/chat/completions", 499)

	page, err := s.RequestLogs(1, 2, 0, "", "")
	if err != nil {
		t.Fatalf("RequestLogs() error = %v", err)
	}
	if page.Total != 5 || len(page.Entries) != 2 {
		t.Fatalf("page total=%d entries=%d, want 5/2", page.Total, len(page.Entries))
	}

	page, err = s.RequestLogs(1, 2, 4, "", "")
	if err != nil {
		t.Fatalf("RequestLogs(offset=4) error = %v", err)
	}
	if page.Total != 5 || len(page.Entries) != 1 {
		t.Fatalf("offset page total=%d entries=%d, want 5/1", page.Total, len(page.Entries))
	}

	page, err = s.RequestLogs(1, 100, 0, "GPT", "")
	if err != nil {
		t.Fatalf("RequestLogs(q) error = %v", err)
	}
	if page.Total != 3 {
		t.Fatalf("q=GPT total=%d, want 3 (case-insensitive)", page.Total)
	}

	page, err = s.RequestLogs(1, 100, 0, "", "5xx")
	if err != nil {
		t.Fatalf("RequestLogs(status) error = %v", err)
	}
	if page.Total != 1 || page.Entries[0].ID != "req-2" {
		t.Fatalf("status=5xx total=%d entries=%+v, want req-2 only", page.Total, page.Entries)
	}

	page, err = s.RequestLogs(1, 100, 0, "", "499")
	if err != nil {
		t.Fatalf("RequestLogs(status=499) error = %v", err)
	}
	if page.Total != 1 || page.Entries[0].ID != "req-5" {
		t.Fatalf("status=499 total=%d, want req-5 only", page.Total)
	}

	page, err = s.RequestLogs(1, 100, 0, "claude", "2xx")
	if err != nil {
		t.Fatalf("RequestLogs(q+status) error = %v", err)
	}
	if page.Total != 1 || page.Entries[0].ID != "req-3" {
		t.Fatalf("q=claude status=2xx total=%d, want req-3 only", page.Total)
	}
}

func TestDeleteRequestLogCascade(t *testing.T) {
	s, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "delog.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	seedLog(t, s, "req-del", "gpt-4o", "openai", "/v1/chat/completions", 200)
	if _, err := s.db.Exec(`UPDATE session_turns SET session_id = ? WHERE request_id = ?`, "sess-1", "req-del"); err != nil {
		t.Fatalf("assign session turn: %v", err)
	}

	found, err := s.DeleteRequestLog("req-del")
	if err != nil || !found {
		t.Fatalf("DeleteRequestLog() = (%v, %v), want (true, nil)", found, err)
	}
	for _, table := range []string{"request_logs", "response_logs", "session_turns"} {
		col := "request_id"
		if table == "request_logs" {
			col = "id"
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM `+table+` WHERE `+col+` = ?`, "req-del").Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if n != 0 {
			t.Errorf("%s rows after delete = %d, want 0 (cascade)", table, n)
		}
	}
	if _, err := s.RequestDetail("req-del"); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("RequestDetail() error = %v, want sql.ErrNoRows", err)
	}

	found, err = s.DeleteRequestLog("req-del")
	if err != nil || found {
		t.Fatalf("second DeleteRequestLog() = (%v, %v), want (false, nil)", found, err)
	}
}

func TestDeleteSessionCascade(t *testing.T) {
	s, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "desess.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	seedLog(t, s, "req-a1", "gpt-4o", "openai", "/v1/chat/completions", 200)
	seedLog(t, s, "req-a2", "gpt-4o", "openai", "/v1/chat/completions", 200)
	seedLog(t, s, "req-b1", "claude-sonnet-4-6", "claude", "/v1/messages", 200)
	for _, pair := range [][2]string{{"req-a1", "sess-a"}, {"req-a2", "sess-a"}, {"req-b1", "sess-b"}} {
		if _, err := s.db.Exec(`UPDATE session_turns SET session_id = ? WHERE request_id = ?`, pair[1], pair[0]); err != nil {
			t.Fatalf("assign turn: %v", err)
		}
	}

	found, err := s.DeleteSession("sess-a")
	if err != nil || !found {
		t.Fatalf("DeleteSession() = (%v, %v), want (true, nil)", found, err)
	}
	page, err := s.RequestLogs(1, 100, 0, "", "")
	if err != nil {
		t.Fatalf("RequestLogs() error = %v", err)
	}
	if page.Total != 1 || page.Entries[0].ID != "req-b1" {
		t.Fatalf("remaining logs = %+v, want only req-b1", page.Entries)
	}
	var turns int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_turns WHERE session_id = 'sess-a'`).Scan(&turns); err != nil {
		t.Fatalf("count turns: %v", err)
	}
	if turns != 0 {
		t.Errorf("sess-a turns after delete = %d, want 0", turns)
	}

	found, err = s.DeleteSession("sess-unknown")
	if err != nil || found {
		t.Fatalf("DeleteSession(unknown) = (%v, %v), want (false, nil)", found, err)
	}
}

func TestLogAndSessionDeleteEndpoints(t *testing.T) {
	s, err := OpenStorage(StorageConfig{Path: filepath.Join(t.TempDir(), "api.db")})
	if err != nil {
		t.Fatalf("OpenStorage() error = %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	gateway, err := NewGateway(Config{
		Providers: map[string]ProviderConfig{"openai": {Name: "openai", BaseURL: "https://api.openai.com/v1"}},
	}, s)
	if err != nil {
		t.Fatalf("NewGateway() error = %v", err)
	}

	seedLog(t, s, "req-api", "gpt-4o", "openai", "/v1/chat/completions", 200)
	if _, err := s.db.Exec(`UPDATE session_turns SET session_id = ? WHERE request_id = ?`, "sess-api", "req-api"); err != nil {
		t.Fatalf("assign turn: %v", err)
	}

	do := func(method, target string) int {
		t.Helper()
		rec := httptest.NewRecorder()
		gateway.ServeWebHTTP(rec, httptest.NewRequest(method, target, nil))
		return rec.Code
	}

	if code := do(http.MethodDelete, "/__report/log"); code != http.StatusBadRequest {
		t.Errorf("DELETE log without id = %d, want 400", code)
	}
	if code := do(http.MethodDelete, "/__report/log?id=req-api"); code != http.StatusNoContent {
		t.Errorf("DELETE log = %d, want 204", code)
	}
	if code := do(http.MethodDelete, "/__report/log?id=req-api"); code != http.StatusNotFound {
		t.Errorf("DELETE log twice = %d, want 404", code)
	}
	if code := do(http.MethodPost, "/__report/log?id=req-api"); code != http.StatusMethodNotAllowed {
		t.Errorf("POST log detail = %d, want 405", code)
	}

	seedLog(t, s, "req-api2", "gpt-4o", "openai", "/v1/chat/completions", 200)
	if _, err := s.db.Exec(`UPDATE session_turns SET session_id = ? WHERE request_id = ?`, "sess-api2", "req-api2"); err != nil {
		t.Fatalf("assign turn: %v", err)
	}
	if code := do(http.MethodDelete, "/__report/session-detail?id=sess-api2"); code != http.StatusNoContent {
		t.Errorf("DELETE session = %d, want 204", code)
	}
	if code := do(http.MethodDelete, "/__report/session-detail?id=sess-api2"); code != http.StatusNotFound {
		t.Errorf("DELETE session twice = %d, want 404", code)
	}
	if code := do(http.MethodGet, "/__report/session-detail?id=sess-api2"); code != http.StatusNotFound {
		t.Errorf("GET deleted session = %d, want 404", code)
	}
}
