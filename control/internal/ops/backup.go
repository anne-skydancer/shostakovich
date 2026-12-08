// SPDX-License-Identifier: GPL-3.0-only

// Package ops provides checksummed platform backup/verification and clean-room
// dry-run migration inventorying for legacy AzuraCast station/playlist JSON exports.
package ops

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// CreatePlatformBackup packages persistent configuration (`platform_state.json`,
// `OWNED.lock`, `sftp_host_ed25519.pem`, and background job metadata — excluding
// large raw audio media unless requested) into an atomic `.tar.gz` archive and
// returns its SHA-256 hex digest.
func CreatePlatformBackup(dataDir, dstArchivePath string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(dstArchivePath), 0o750); err != nil {
		return "", err
	}
	tmpPath := dstArchivePath + ".tmp"
	outFile, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}

	hasher := sha256.New()
	mw := io.MultiWriter(outFile, hasher)
	gzw := gzip.NewWriter(mw)
	tw := tar.NewWriter(gzw)

	candidates := []string{
		"platform_state.json",
		"OWNED.lock",
		"sftp_host_ed25519.pem",
		"background_jobs.json",
	}

	writtenEntries := 0
	for _, rel := range candidates {
		srcPath := filepath.Join(dataDir, rel)
		info, statErr := os.Stat(srcPath)
		if statErr != nil || info.IsDir() {
			continue
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			_ = outFile.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		hdr.Name = rel
		if err := tw.WriteHeader(hdr); err != nil {
			_ = outFile.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		f, err := os.Open(srcPath)
		if err != nil {
			_ = outFile.Close()
			_ = os.Remove(tmpPath)
			return "", err
		}
		_, copyErr := io.Copy(tw, f)
		_ = f.Close()
		if copyErr != nil {
			_ = outFile.Close()
			_ = os.Remove(tmpPath)
			return "", copyErr
		}
		writtenEntries++
	}

	if writtenEntries == 0 {
		_ = outFile.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("ops: no platform state files found in %s", dataDir)
	}

	if err := tw.Close(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := gzw.Close(); err != nil {
		_ = outFile.Close()
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := outFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	if err := os.Rename(tmpPath, dstArchivePath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

// VerifyPlatformBackup inspects a `.tar.gz` backup archive, rejects any path-traversal
// tar headers, and returns the list of contained entries.
func VerifyPlatformBackup(archivePath string) ([]string, error) {
	f, err := os.Open(archivePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	gzr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer gzr.Close()

	tr := tar.NewReader(gzr)
	var names []string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		clean := filepath.ToSlash(filepath.Clean(hdr.Name))
		if strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "..") {
			return nil, fmt.Errorf("ops: unsafe tar entry path %q", hdr.Name)
		}
		if _, err := io.Copy(io.Discard, tr); err != nil {
			return nil, err
		}
		names = append(names, clean)
	}
	return names, nil
}
