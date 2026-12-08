// SPDX-License-Identifier: GPL-3.0-only
//go:build !linux

package sandbox

import "runtime"

type Policy struct {
	ReadOnlyPaths  []string
	ReadWritePaths []string
}

type Report struct {
	Platform       string `json:"platform"`
	NoNewPrivs     bool   `json:"no_new_privs"`
	NonDumpable    bool   `json:"non_dumpable"`
	LandlockActive bool   `json:"landlock_active"`
	Note           string `json:"note,omitempty"`
}

// ApplySelfSandbox is a clean no-op on FreeBSD (where VNET jail + nullfs nosuid,noexec
// enforce kernel isolation) and developer workstations.
func ApplySelfSandbox(_ Policy) Report {
	note := "non-linux platform"
	if runtime.GOOS == "freebsd" {
		note = "FreeBSD jail + nullfs nosuid,noexec kernel isolation"
	}
	return Report{
		Platform: runtime.GOOS,
		Note:     note,
	}
}
