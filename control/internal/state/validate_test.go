// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestValidatePublicHost(t *testing.T) {
	good := []string{"radio.example.org", "localhost", "stream.skydancer.net", "a-b.c", "192.0.2.10", "2001:db8::1", "radio.example.org."}
	bad := []string{"", "radio.example.org:8443", "https://radio.example.org", "radio.example.org/path", "radio example.org",
		"-bad.example.org", "bad-.example.org", "radio..example.org", "radio_station.example.org", strings.Repeat("a", 64) + ".org", "fe80::1%eth0"}
	for _, h := range good {
		if err := ValidatePublicHost(h); err != nil {
			t.Errorf("ValidatePublicHost(%q) = %v, want ok", h, err)
		}
	}
	for _, h := range bad {
		if err := ValidatePublicHost(h); !errors.Is(err, ErrInvalidPublicHost) {
			t.Errorf("ValidatePublicHost(%q) = %v, want ErrInvalidPublicHost", h, err)
		}
	}
}

func TestClaimRejectsHostWithPort(t *testing.T) {
	st, err := Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	tok, _ := os.ReadFile(st.ClaimTokenPath())
	_, err = st.ClaimInitialOwner(strings.TrimSpace(string(tok)), false, "owner@example.net", "Owner", "correct-horse-battery", "radio.example.org:8443")
	if !errors.Is(err, ErrInvalidPublicHost) {
		t.Fatalf("claim with port: got %v, want ErrInvalidPublicHost", err)
	}
	if !st.IsUnclaimed() {
		t.Fatal("a rejected claim must leave the platform unclaimed")
	}
}

func TestCreateStationValidatesPresetAndTimezone(t *testing.T) {
	st, err := Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateStation(CreateStationInput{Slug: "a", DSPPreset: "general"}); !errors.Is(err, ErrInvalidDSPPreset) {
		t.Fatalf("preset %q: got %v, want ErrInvalidDSPPreset", "general", err)
	}
	if _, err := st.CreateStation(CreateStationInput{Slug: "b", Timezone: "Mars/Olympus_Mons"}); !errors.Is(err, ErrInvalidTimezone) {
		t.Fatalf("bad timezone: got %v, want ErrInvalidTimezone", err)
	}
	if _, err := st.CreateStation(CreateStationInput{Slug: "c", DSPPreset: "general_radio", Timezone: "Europe/Lisbon"}); err != nil {
		t.Fatalf("valid station rejected: %v", err)
	}
	if _, err := st.UpdateBroadcastSettings("c", "general", false, false, 0); !errors.Is(err, ErrInvalidDSPPreset) {
		t.Fatalf("UpdateBroadcastSettings bad preset: got %v", err)
	}
}

// TestDSPPresetsMatchEngineFixture pairs with the Rust test
// engine/crates/shostakovich-dsp/tests/preset_contract.rs.
func TestDSPPresetsMatchEngineFixture(t *testing.T) {
	raw, err := os.ReadFile("testdata/dsp_presets.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture []string
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fixture, ValidDSPPresets) {
		t.Fatalf("ValidDSPPresets = %v, fixture = %v", ValidDSPPresets, fixture)
	}
}
