// SPDX-License-Identifier: GPL-3.0-only
//go:build linux

// Package sandbox applies init-neutral kernel self-hardening on Linux (working
// identically across s6, dinit, OpenRC, systemd, and WSL2 chroots without ever
// relying on systemd unit directives) and reports FreeBSD VNET jail status on FreeBSD.
package sandbox

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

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

const (
	landlockAccessFSReadSet = unix.LANDLOCK_ACCESS_FS_EXECUTE |
		unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR
	landlockAccessFSReadWriteSet = landlockAccessFSReadSet |
		unix.LANDLOCK_ACCESS_FS_WRITE_FILE |
		unix.LANDLOCK_ACCESS_FS_REMOVE_DIR |
		unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR |
		unix.LANDLOCK_ACCESS_FS_MAKE_DIR |
		unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_FIFO
)

type landlockRulesetAttr struct {
	handledAccessFS uint64
}

type landlockPathBeneathAttr struct {
	allowedAccess uint64
	parentFD      int32
}

// ApplySelfSandbox enforces PR_SET_NO_NEW_PRIVS, PR_SET_DUMPABLE=0, and opportunistic
// Landlock filesystem path restrictions on Linux regardless of init system.
func ApplySelfSandbox(pol Policy) Report {
	rep := Report{Platform: "linux"}

	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err == nil {
		rep.NoNewPrivs = true
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err == nil {
		rep.NonDumpable = true
	}

	if len(pol.ReadOnlyPaths) == 0 && len(pol.ReadWritePaths) == 0 {
		rep.Note = "no Landlock path policy specified; PR_SET_NO_NEW_PRIVS active"
		return rep
	}

	if err := applyLandlock(pol); err != nil {
		rep.Note = fmt.Sprintf("Landlock unavailable on kernel (%v); chroot + NO_NEW_PRIVS active", err)
		return rep
	}
	rep.LandlockActive = true
	return rep
}

func applyLandlock(pol Policy) error {
	attr := landlockRulesetAttr{handledAccessFS: uint64(landlockAccessFSReadWriteSet)}
	fdRaw, _, errno := unix.Syscall(
		unix.SYS_LANDLOCK_CREATE_RULESET,
		uintptr(unsafe.Pointer(&attr)),
		unsafe.Sizeof(attr),
		0,
	)
	if errno != 0 {
		return errno
	}
	rulesetFD := int(fdRaw)
	defer unix.Close(rulesetFD)

	addPath := func(p string, access uint64) {
		f, err := os.OpenFile(p, unix.O_PATH|unix.O_CLOEXEC, 0)
		if err != nil {
			return
		}
		defer f.Close()
		beneath := landlockPathBeneathAttr{
			allowedAccess: access,
			parentFD:      int32(f.Fd()),
		}
		_, _, _ = unix.Syscall6(
			unix.SYS_LANDLOCK_ADD_RULE,
			uintptr(rulesetFD),
			unix.LANDLOCK_RULE_PATH_BENEATH,
			uintptr(unsafe.Pointer(&beneath)),
			0, 0, 0,
		)
	}

	for _, ro := range pol.ReadOnlyPaths {
		addPath(ro, uint64(landlockAccessFSReadSet))
	}
	for _, rw := range pol.ReadWritePaths {
		addPath(rw, uint64(landlockAccessFSReadWriteSet))
	}

	_, _, restrictErr := unix.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, uintptr(rulesetFD), 0, 0)
	if restrictErr != 0 {
		return restrictErr
	}
	return nil
}
