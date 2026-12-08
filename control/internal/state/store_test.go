// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOneTimeClaimPermanentlyDisarmsSetupEvenOnStateLoss(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir, "radio.example.net")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if !st.IsUnclaimed() {
		t.Fatal("expected fresh store to be UNCLAIMED")
	}

	tokBytes, err := os.ReadFile(st.ClaimTokenPath())
	if err != nil {
		t.Fatalf("read claim.token: %v", err)
	}

	if _, err := st.ClaimInitialOwner("wrong-secret", false, "owner@example.net", "Owner", "correct-horse-battery", ""); !errors.Is(err, ErrInvalidClaimCode) {
		t.Fatalf("expected ErrInvalidClaimCode, got %v", err)
	}

	codes, err := st.ClaimInitialOwner(strings.TrimSpace(string(tokBytes)), false, "owner@example.net", "Owner", "correct-horse-battery", "radio.example.net")
	if err != nil {
		t.Fatalf("ClaimInitialOwner: %v", err)
	}
	if len(codes) != 8 {
		t.Fatalf("expected 8 recovery codes, got %d", len(codes))
	}
	if st.IsUnclaimed() {
		t.Fatal("expected OWNED after claim")
	}
	if _, err := os.Stat(st.ClaimTokenPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expected claim.token to be deleted after claim")
	}

	// Second claim attempt must fail
	if _, err := st.ClaimInitialOwner("", true, "attacker@example.net", "Attacker", "long-password-123", ""); !errors.Is(err, ErrAlreadyClaimed) {
		t.Fatalf("expected ErrAlreadyClaimed, got %v", err)
	}

	// Simulate database loss (deleting platform_state.json while OWNED.lock survives):
	// Open MUST fail closed with ErrSetupLocked rather than re-opening setup!
	if err := os.Remove(filepath.Join(dir, "platform_state.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, "radio.example.net"); !errors.Is(err, ErrSetupLocked) {
		t.Fatalf("expected ErrSetupLocked on missing state with OWNED.lock, got %v", err)
	}
}

func TestMetadataServicesAllDisabledByDefault(t *testing.T) {
	st, err := Open(t.TempDir(), "localhost")
	if err != nil {
		t.Fatal(err)
	}
	svcs := st.ListMetadataServices()
	if len(svcs) != 3 {
		t.Fatalf("expected 3 metadata services, got %d", len(svcs))
	}
	for _, svc := range svcs {
		if svc.Enabled {
			t.Fatalf("service %s must be OFF by default", svc.ServiceKey)
		}
	}
}
