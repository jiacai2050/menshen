package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// captureDir is the runtime state root (user home, not the workspace or /tmp).
// MENSHEN_CAPTURE_DIR overrides it (used by tests and custom deployments).
func captureDir() string {
	if d := os.Getenv("MENSHEN_CAPTURE_DIR"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".menshen-capture"
	}
	return filepath.Join(home, ".gemini", "menshen-capture")
}

// safeID rejects ids that could escape the state directory when used as a file
// name (path separators or parent traversal).
func safeID(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\") && !strings.Contains(s, "..")
}

type cursor struct {
	LastStepIndex int    `json:"last_step_index"`
	UpdatedAt     string `json:"updated_at"`
}

func statePath(conv string) string {
	return filepath.Join(captureDir(), "state", conv+".json")
}

// loadCursor returns the last ingested step_index for conv, or -1 when unknown.
func loadCursor(conv string) int {
	if !safeID(conv) {
		return -1
	}
	data, err := os.ReadFile(statePath(conv))
	if err != nil {
		return -1
	}
	var c cursor
	if json.Unmarshal(data, &c) != nil {
		return -1
	}
	return c.LastStepIndex
}

// saveCursor atomically persists the cursor (write temp + rename).
func saveCursor(conv string, last int) error {
	if !safeID(conv) {
		return fmt.Errorf("unsafe conversation id %q", conv)
	}
	dir := filepath.Join(captureDir(), "state")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(cursor{LastStepIndex: last, UpdatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		return err
	}
	path := statePath(conv)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func spoolDir() string { return filepath.Join(captureDir(), "spool") }

// spoolPayload parks a failed payload for retry, written atomically so a crash
// mid-write cannot leave a half-written JSON file.
func spoolPayload(p Payload) error {
	if !safeID(p.ID) {
		return fmt.Errorf("unsafe payload id %q", p.ID)
	}
	if err := os.MkdirAll(spoolDir(), 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	path := filepath.Join(spoolDir(), p.ID+".json")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
