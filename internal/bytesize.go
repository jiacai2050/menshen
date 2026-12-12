package menshen

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// ByteSize is a byte count decoded from a TOML size string such as "5MB",
// "10mb", or "512KB". Plain integers are rejected.
// Units are case-insensitive and 1024-based: KB, MB, GB, TB.
// Zero means the field-specific "unlimited" semantics.
type ByteSize int64

var byteSizeUnits = map[string]float64{
	"b":  1,
	"kb": 1 << 10,
	"mb": 1 << 20,
	"gb": 1 << 30,
	"tb": 1 << 40,
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (b *ByteSize) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	idx := strings.IndexFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r == '.')
	})
	if idx <= 0 {
		return fmt.Errorf("invalid size %q: want a string like \"5MB\" or \"512KB\"", text)
	}
	num, err := strconv.ParseFloat(s[:idx], 64)
	mult, ok := byteSizeUnits[strings.ToLower(strings.TrimSpace(s[idx:]))]
	if err != nil || !ok || num*mult > math.MaxInt64 {
		return fmt.Errorf("invalid size %q: want a string like \"5MB\" or \"512KB\"", text)
	}
	*b = ByteSize(int64(num * mult))
	return nil
}

// MarshalText implements encoding.TextMarshaler so TOML snapshots round-trip
// with exact byte precision (e.g. "5242880B").
func (b ByteSize) MarshalText() ([]byte, error) {
	return []byte(strconv.FormatInt(int64(b), 10) + "B"), nil
}
