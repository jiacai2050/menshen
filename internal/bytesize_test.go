package menshen

import (
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
)

func TestByteSizeUnmarshalTOML(t *testing.T) {
	tests := []struct {
		name    string
		toml    string
		want    int64
		wantErr string
	}{
		{name: "MB", toml: `s = "5MB"`, want: 5 << 20},
		{name: "KB", toml: `s = "512KB"`, want: 512 << 10},
		{name: "GB", toml: `s = "1GB"`, want: 1 << 30},
		{name: "bytes", toml: `s = "30B"`, want: 30},
		{name: "zero", toml: `s = "0B"`, want: 0},
		{name: "fractional", toml: `s = "1.5KB"`, want: 1536},
		{name: "space before unit", toml: `s = "5 MB"`, want: 5 << 20},
		{name: "lowercase unit", toml: `s = "5mb"`, want: 5 << 20},
		{name: "mixed case unit", toml: `s = "5Mb"`, want: 5 << 20},
		{name: "IEC unit rejected", toml: `s = "5MiB"`, wantErr: "invalid size"},
		{name: "integer rejected", toml: `s = 5242880`, wantErr: "invalid size"},
		{name: "bare numeric string rejected", toml: `s = "45"`, wantErr: "invalid size"},
		{name: "empty string", toml: `s = ""`, wantErr: "invalid size"},
		{name: "unknown unit", toml: `s = "5XB"`, wantErr: "invalid size"},
		{name: "negative rejected", toml: `s = "-1B"`, wantErr: "invalid size"},
		{name: "missing number", toml: `s = "MiB"`, wantErr: "invalid size"},
		{name: "float rejected", toml: `s = 1.5`, wantErr: "invalid size"},
		{name: "overflow rejected", toml: `s = "9999999TB"`, wantErr: "invalid size"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var doc struct {
				S ByteSize `toml:"s"`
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
			if got := int64(doc.S); got != tt.want {
				t.Fatalf("size = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestByteSizeMarshalRoundTrip(t *testing.T) {
	for _, want := range []int64{0, 30, 5 << 20, 10 << 20} {
		doc := struct {
			S ByteSize `toml:"s"`
		}{S: ByteSize(want)}
		raw, err := toml.Marshal(doc)
		if err != nil {
			t.Fatalf("Marshal() error = %v", err)
		}
		var back struct {
			S ByteSize `toml:"s"`
		}
		if err := toml.Unmarshal(raw, &back); err != nil {
			t.Fatalf("Unmarshal(%q) error = %v", raw, err)
		}
		if got := int64(back.S); got != want {
			t.Fatalf("round-trip %q: size = %d, want %d", raw, got, want)
		}
	}
}
