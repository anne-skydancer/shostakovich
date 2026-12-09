// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	// Embed the IANA zone database so station timezones resolve inside a
	// jail or chroot that has no /usr/share/zoneinfo.
	_ "time/tzdata"
)

// ValidDSPPresets lists the engine's DspPreset values (serde snake_case).
// Kept in step with the Rust enum by testdata/dsp_presets.json, which both
// the Go and Rust test suites compare against.
var ValidDSPPresets = []string{"classical", "general_radio", "talk_podcast", "custom"}

var (
	// ErrInvalidPublicHost rejects anything that is not a bare DNS name or IP
	// address: no port, scheme, path or whitespace.
	ErrInvalidPublicHost = errors.New("state: public host must be a bare hostname or IP address (no port, scheme or path)")
	ErrInvalidDSPPreset  = errors.New("state: unknown dsp_preset")
	ErrInvalidTimezone   = errors.New("state: unknown IANA timezone")
)

var hostLabelRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

// ValidatePublicHost accepts a DNS hostname (RFC 1123 labels, at most 253
// characters) or a literal IPv4/IPv6 address. It is applied at claim time so
// an unusable value is refused up front instead of making every later
// nginx render fail.
func ValidatePublicHost(host string) error {
	h := strings.TrimSpace(host)
	if h == "" || len(h) > 253 {
		return ErrInvalidPublicHost
	}
	if addr, err := netip.ParseAddr(h); err == nil && addr.Zone() == "" {
		return nil
	}
	for _, label := range strings.Split(strings.TrimSuffix(h, "."), ".") {
		if !hostLabelRe.MatchString(label) {
			return ErrInvalidPublicHost
		}
	}
	return nil
}

// ValidateDSPPreset reports whether preset is one the engine accepts.
func ValidateDSPPreset(preset string) error {
	if slices.Contains(ValidDSPPresets, preset) {
		return nil
	}
	return fmt.Errorf("%w %q (want one of %s)", ErrInvalidDSPPreset, preset, strings.Join(ValidDSPPresets, ", "))
}

// ValidateTimezone reports whether tz is a known IANA zone name.
func ValidateTimezone(tz string) error {
	if tz == "" || strings.EqualFold(tz, "local") {
		return fmt.Errorf("%w %q", ErrInvalidTimezone, tz)
	}
	if _, err := time.LoadLocation(tz); err != nil {
		return fmt.Errorf("%w %q", ErrInvalidTimezone, tz)
	}
	return nil
}
