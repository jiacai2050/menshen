package agy

import (
	"os"
	"path/filepath"
	"time"

	"github.com/jiacai2050/menshen/internal/hookutil"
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

func safeID(s string) bool { return hookutil.SafeID(s) }

type cursor struct {
	LastStepIndex int    `json:"last_step_index"`
	UpdatedAt     string `json:"updated_at"`
}

func statePath(conv string) string { return hookutil.StatePath(captureDir(), conv) }
func spoolDir() string             { return hookutil.SpoolDir(captureDir()) }

// loadCursor returns the last ingested step_index for conv, or -1 when unknown.
func loadCursor(conv string) int {
	var c cursor
	if !hookutil.LoadCursor(captureDir(), conv, &c) {
		return -1
	}
	return c.LastStepIndex
}

// saveCursor atomically persists the cursor (write temp + rename).
func saveCursor(conv string, last int) error {
	return hookutil.SaveCursor(captureDir(), conv, cursor{
		LastStepIndex: last,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	})
}

// spoolPayload parks a failed payload for retry, written atomically.
func spoolPayload(p Payload) error {
	return hookutil.SpoolPayload(captureDir(), p)
}
