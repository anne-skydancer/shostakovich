// SPDX-License-Identifier: GPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Forbidden substrings inside generated station vhost snippets to prevent privilege
// escalation or arbitrary module execution if a runtime file were tampered with.
var forbiddenNginxDirectives = []string{
	"load_module",
	"lua_",
	"content_by_lua",
	"access_by_lua",
	"perl_modules",
	"perl_set",
	"user ",
	"user\t",
	"/etc/shadow",
	"/etc/master.passwd",
}

// ValidateNginxSnippet inspects a rendered nginx snippet before installing or testing it.
func ValidateNginxSnippet(conf string) error {
	if strings.TrimSpace(conf) == "" {
		return errors.New("edge: empty nginx configuration")
	}
	lower := strings.ToLower(conf)
	for _, bad := range forbiddenNginxDirectives {
		if strings.Contains(lower, bad) {
			return fmt.Errorf("edge: forbidden directive or path %q in generated nginx snippet", bad)
		}
	}
	return nil
}

// StageValidateAndReloadNginx atomically stages `candidatePath` to `activeIncludePath`,
// runs `<nginxBin> -t`, rolls back to last-known-good immediately if `nginx -t` fails,
// and triggers `<nginxBin> -s reload` on success.
func StageValidateAndReloadNginx(ctx context.Context, candidatePath, activeIncludePath, nginxBin string) error {
	if nginxBin == "" {
		nginxBin = "nginx"
	}
	candidateBytes, err := os.ReadFile(candidatePath)
	if err != nil {
		return fmt.Errorf("read candidate nginx config: %w", err)
	}
	if err := ValidateNginxSnippet(string(candidateBytes)); err != nil {
		return err
	}

	backupPath := activeIncludePath + ".last_good"
	hadPrevious := false
	if prevBytes, err := os.ReadFile(activeIncludePath); err == nil {
		hadPrevious = true
		if err := WriteAtomicFile(backupPath, prevBytes, 0o644); err != nil {
			return fmt.Errorf("write backup %s: %w", backupPath, err)
		}
	}

	if err := WriteAtomicFile(activeIncludePath, candidateBytes, 0o644); err != nil {
		return fmt.Errorf("stage active nginx config: %w", err)
	}

	cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	testOut, testErr := exec.CommandContext(cmdCtx, nginxBin, "-t").CombinedOutput()
	if testErr != nil {
		// Roll back immediately to last-known-good so nginx never stays broken!
		if hadPrevious {
			if prevBytes, rErr := os.ReadFile(backupPath); rErr == nil {
				_ = WriteAtomicFile(activeIncludePath, prevBytes, 0o644)
			}
		} else {
			_ = os.Remove(activeIncludePath)
		}
		return fmt.Errorf("nginx -t failed (rolled back to last-known-good): %v: %s", testErr, strings.TrimSpace(string(testOut)))
	}

	reloadOut, reloadErr := exec.CommandContext(cmdCtx, nginxBin, "-s", "reload").CombinedOutput()
	if reloadErr != nil {
		return fmt.Errorf("nginx -s reload failed: %v: %s", reloadErr, strings.TrimSpace(string(reloadOut)))
	}
	return nil
}
