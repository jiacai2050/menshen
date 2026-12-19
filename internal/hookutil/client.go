package hookutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// PostPayload sends p to endpoint/__ingest. It returns the HTTP status (0 on
// transport error) and a non-nil error for any non-200 outcome.
func PostPayload(client *http.Client, endpoint, token string, p Payload) (int, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return 0, err
	}
	url := strings.TrimRight(endpoint, "/") + IngestPath
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, fmt.Errorf("ingest returned status %d", resp.StatusCode)
	}
	return resp.StatusCode, nil
}

// isPermanentStatus reports client errors that will not succeed on retry.
// 401/403 are kept so fixing a misconfigured or rotated token can backfill.
func isPermanentStatus(status int) bool {
	switch status {
	case http.StatusBadRequest,
		http.StatusNotFound,
		http.StatusMethodNotAllowed,
		http.StatusRequestEntityTooLarge,
		http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// RetrySpool replays previously spooled payloads under baseDir. Corrupt files
// and permanently rejected 4xx responses are removed; auth/5xx/transport errors
// stop the retry round so an unreachable or misconfigured server never stalls
// the hook.
func RetrySpool(client *http.Client, baseDir, endpoint, token string) {
	dir := SpoolDir(baseDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var p Payload
		if json.Unmarshal(data, &p) != nil {
			_ = os.Remove(path)
			continue
		}
		status, err := PostPayload(client, endpoint, token, p)
		if err == nil {
			_ = os.Remove(path)
			continue
		}
		if isPermanentStatus(status) {
			_ = os.Remove(path)
			continue
		}
		return
	}
}
