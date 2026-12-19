package agy

import "testing"

func TestSafeID(t *testing.T) {
	for _, bad := range []string{"", "a/b", "a\\b", "../x", "a..b"} {
		if safeID(bad) {
			t.Errorf("safeID(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"conv-123", "agy-conv-1", "fed6c094-775d"} {
		if !safeID(good) {
			t.Errorf("safeID(%q) = false, want true", good)
		}
	}
}
