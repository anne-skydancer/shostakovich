// SPDX-License-Identifier: GPL-3.0-only

package sandbox

import (
	"runtime"
	"testing"
)

func TestApplySelfSandboxReportsCurrentPlatform(t *testing.T) {
	rep := ApplySelfSandbox(Policy{})
	if rep.Platform != runtime.GOOS {
		t.Fatalf("expected platform %q, got %+v", runtime.GOOS, rep)
	}
}
