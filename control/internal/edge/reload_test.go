// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateNginxSnippetRejectsForbiddenDirectives(t *testing.T) {
	if err := ValidateNginxSnippet("server { listen 80; server_name radio.local; }"); err != nil {
		t.Fatalf("unexpected error on clean vhost: %v", err)
	}
	for _, bad := range []string{
		"load_module modules/ngx_http_perl_module.so;",
		"content_by_lua_block { os.execute('id') }",
		"alias /etc/master.passwd;",
	} {
		if err := ValidateNginxSnippet(bad); err == nil {
			t.Fatalf("expected ValidateNginxSnippet to reject %q", bad)
		}
	}
}

func TestStageValidateAndReloadNginxRollsBackOnTestFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test runs on FreeBSD/Linux")
	}
	ctx := context.Background()
	tmp := t.TempDir()

	activePath := filepath.Join(tmp, "active.conf")
	goodCandidate := filepath.Join(tmp, "good.conf")
	badCandidate := filepath.Join(tmp, "bad.conf")
	fakeNginx := filepath.Join(tmp, "fake-nginx.sh")

	// Fake nginx fails `nginx -t` if active.conf contains "BROKEN_SYNTAX"
	script := "#!/bin/sh\nif [ \"$1\" = \"-t\" ]; then\n  if grep -q BROKEN_SYNTAX \"" + activePath + "\"; then\n    echo 'emerg: invalid directive BROKEN_SYNTAX' >&2\n    exit 1\n  fi\n  exit 0\nfi\nexit 0\n"
	if err := os.WriteFile(fakeNginx, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goodCandidate, []byte("server { listen 80; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badCandidate, []byte("server { BROKEN_SYNTAX; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Stage good config -> succeeds
	if err := StageValidateAndReloadNginx(ctx, goodCandidate, activePath, fakeNginx); err != nil {
		t.Fatalf("expected good config reload to succeed: %v", err)
	}

	// 2. Stage broken config -> fails `nginx -t` and automatically rolls back to good config!
	err := StageValidateAndReloadNginx(ctx, badCandidate, activePath, fakeNginx)
	if err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("expected rollback error on broken config, got: %v", err)
	}
	restored, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(restored), "BROKEN_SYNTAX") || !strings.Contains(string(restored), "listen 80;") {
		t.Fatalf("rollback failed; active.conf contains: %s", string(restored))
	}
}
