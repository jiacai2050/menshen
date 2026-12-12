package menshen

import (
	"strings"
	"testing"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

func TestDurationUnmarshalTOML(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		want    time.Duration
		wantErr string
	}{
		{name: "string seconds", toml: `d = "300s"`, want: 300 * time.Second},
		{name: "string minutes", toml: `d = "5m"`, want: 5 * time.Minute},
		{name: "string compound", toml: `d = "1h30m"`, want: 90 * time.Minute},
		{name: "string zero", toml: `d = "0s"`, want: 0},
		{name: "negative string", toml: `d = "-5s"`, want: -5 * time.Second},
		{name: "integer rejected", toml: `d = 45`, wantErr: "invalid duration"},
		{name: "integer zero rejected", toml: `d = 0`, wantErr: "invalid duration"},
		{name: "numeric string rejected", toml: `d = "45"`, wantErr: "invalid duration"},
		{name: "bare zero string rejected", toml: `d = "0"`, wantErr: "invalid duration"},
		{name: "invalid string", toml: `d = "abc"`, wantErr: "invalid duration"},
		{name: "empty string", toml: `d = ""`, wantErr: "invalid duration"},
		{name: "float rejected", toml: `d = 1.5`, wantErr: "invalid duration"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc struct {
				D Duration `toml:"d"`
			}
			err := toml.Unmarshal([]byte(tt.toml), &doc)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Unmarshal() error = %v, want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Unmarshal() error = %v", err)
			}
			if got := time.Duration(doc.D); got != tt.want {
				t.Fatalf("duration = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDurationMarshalRoundTrip(t *testing.T) {
	for _, want := range []time.Duration{0, 45 * time.Second, 5 * time.Minute, 90 * time.Minute} {
		doc := struct {
			D Duration `toml:"d"`
		}{D: Duration(want)}
		raw, err := toml.Marshal(doc)
		if err != nil {
			t.Fatalf("Marshal() error = %v", err)
		}
		var back struct {
			D Duration `toml:"d"`
		}
		if err := toml.Unmarshal(raw, &back); err != nil {
			t.Fatalf("Unmarshal(%q) error = %v", raw, err)
		}
		if got := time.Duration(back.D); got != want {
			t.Fatalf("round-trip %q: duration = %v, want %v", raw, got, want)
		}
	}
}

func TestDurationSeconds(t *testing.T) {
	if got := Duration(90 * time.Minute).Seconds(); got != 5400 {
		t.Fatalf("Seconds() = %d, want 5400", got)
	}
	if got := Duration(1500 * time.Millisecond).Seconds(); got != 1 {
		t.Fatalf("Seconds() truncation = %d, want 1", got)
	}
}
