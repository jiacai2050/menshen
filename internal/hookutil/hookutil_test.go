package hookutil

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSafeID(t *testing.T) {
	for _, bad := range []string{"", "a/b", "a\\b", "../x", "a..b"} {
		if SafeID(bad) {
			t.Errorf("SafeID(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"conv-1", "copilot-uuid", "abc123"} {
		if !SafeID(good) {
			t.Errorf("SafeID(%q) = false, want true", good)
		}
	}
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	if got := ExpandHome("~/x/y"); got != filepath.Join(home, "x/y") {
		t.Errorf("ExpandHome(~/x/y) = %q", got)
	}
	if got := ExpandHome("/abs/path"); got != "/abs/path" {
		t.Errorf("ExpandHome(abs) = %q, want unchanged", got)
	}
}

func TestWriteAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "f.json")
	if err := WriteAtomic(path, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WriteAtomic(path, []byte("two")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "two" {
		t.Fatalf("content = %q (err %v), want two", data, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind after rename")
	}
}

func TestCursorRoundtrip(t *testing.T) {
	dir := t.TempDir()
	type cur struct {
		Last int `json:"last"`
	}
	if LoadCursor(dir, "conv", &cur{}) {
		t.Fatal("missing cursor should return false")
	}
	if err := SaveCursor(dir, "conv", cur{Last: 7}); err != nil {
		t.Fatal(err)
	}
	var c cur
	if !LoadCursor(dir, "conv", &c) || c.Last != 7 {
		t.Fatalf("roundtrip c = %+v, want Last=7", c)
	}
	if err := SaveCursor(dir, "../evil", cur{}); err == nil {
		t.Fatal("unsafe id should error")
	}
}

func TestPostPayloadStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != IngestPath {
			t.Errorf("path = %q, want %q", r.URL.Path, IngestPath)
		}
		http.Error(w, "nope", http.StatusBadRequest)
	}))
	defer server.Close()

	status, err := PostPayload(server.Client(), server.URL, "", Payload{ID: "x"})
	if err == nil || status != http.StatusBadRequest {
		t.Fatalf("status=%d err=%v, want 400 + error", status, err)
	}
}

func TestRetrySpoolRemovesSuccessAndPermanent(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var p Payload
		_ = json.Unmarshal(body, &p)
		if p.ID == "bad" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"ingested":true}`))
	}))
	defer server.Close()

	for _, id := range []string{"ok", "bad"} {
		if err := SpoolPayload(dir, Payload{ID: id, SessionID: "s", Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(SpoolDir(dir), "corrupt.json"), []byte("{bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	RetrySpool(server.Client(), dir, server.URL, "")

	entries, err := os.ReadDir(SpoolDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("spool has %d files, want 0 (200/400/corrupt all removed)", len(entries))
	}
}

func TestRetrySpoolStopsOnRetryableError(t *testing.T) {
	dir := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "auth", http.StatusUnauthorized)
	}))
	defer server.Close()

	// "auth" sorts before "ok"; its 401 is retryable, so the round stops and
	// "ok" is left untouched for a later run.
	for _, id := range []string{"auth", "ok"} {
		if err := SpoolPayload(dir, Payload{ID: id, SessionID: "s", Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	RetrySpool(server.Client(), dir, server.URL, "")

	entries, err := os.ReadDir(SpoolDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("spool has %d files, want 2 (401 stops the round, nothing dropped)", len(entries))
	}
}
