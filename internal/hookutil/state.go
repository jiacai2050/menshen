package hookutil

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SafeID rejects ids that could escape the state directory when used as a file
// name (path separators or parent traversal).
func SafeID(s string) bool {
	return s != "" && !strings.ContainsAny(s, "/\\") && !strings.Contains(s, "..")
}

// ExpandHome resolves a leading "~/" using the current user's home directory.
func ExpandHome(path string) string {
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, rest)
		}
	}
	return path
}

// WriteAtomic writes data to path via a unique temp file in the same directory
// + rename, restricting permissions so captured prompts are not world-readable.
func WriteAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func StatePath(baseDir, conv string) string {
	return filepath.Join(baseDir, "state", conv+".json")
}

func SpoolDir(baseDir string) string {
	return filepath.Join(baseDir, "spool")
}

// LoadCursor reads a JSON cursor file into out. Returns false when missing or invalid.
func LoadCursor(baseDir, conv string, out any) bool {
	if !SafeID(conv) {
		return false
	}
	data, err := os.ReadFile(StatePath(baseDir, conv))
	if err != nil {
		return false
	}
	return json.Unmarshal(data, out) == nil
}

// SaveCursor atomically writes a JSON cursor file for conv.
func SaveCursor(baseDir, conv string, cursor any) error {
	if !SafeID(conv) {
		return fmt.Errorf("unsafe conversation id %q", conv)
	}
	data, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	return WriteAtomic(StatePath(baseDir, conv), data)
}

// SpoolPayload parks a failed payload for retry, written atomically so a crash
// mid-write cannot leave a half-written JSON file.
func SpoolPayload(baseDir string, p Payload) error {
	if !SafeID(p.ID) {
		return fmt.Errorf("unsafe payload id %q", p.ID)
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return WriteAtomic(filepath.Join(SpoolDir(baseDir), p.ID+".json"), data)
}
