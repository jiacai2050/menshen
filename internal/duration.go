package menshen

import (
	"fmt"
	"strings"
	"time"
)

// Duration is a time.Duration decoded from a TOML duration string such as
// "300s", "5m", or "1h30m" (time.ParseDuration). Plain integers are rejected.
//
// Zero means the field-specific "disabled" semantics (no timeout / no expiry).
type Duration time.Duration

// UnmarshalText implements encoding.TextUnmarshaler.
func (d *Duration) UnmarshalText(text []byte) error {
	s := string(text)
	dur, err := time.ParseDuration(s)
	// time.ParseDuration accepts a bare "0" (also "+0"/"-0") without a unit.
	// Require an explicit unit so TOML integers like `timeout = 0` are rejected.
	if err != nil || strings.Trim(s, "+-") == "0" {
		return fmt.Errorf("invalid duration %q: want a string like \"300s\" or \"5m\"", text)
	}
	*d = Duration(dur)
	return nil
}

// MarshalText implements encoding.TextMarshaler so TOML snapshots round-trip
// as duration strings (e.g. "5m0s").
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// Seconds returns the duration as whole seconds, truncating sub-second parts.
func (d Duration) Seconds() int64 {
	return int64(time.Duration(d) / time.Second)
}
