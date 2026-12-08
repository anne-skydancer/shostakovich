// SPDX-License-Identifier: GPL-3.0-only

package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// LookaheadCache enforces Shostakovich's broadcast safety invariant ("Never Stream Live
// Over the Network"): remote SFTP/WebDAV tracks and albums are pre-fetched ahead of
// airtime into a bounded local disk cache, with LRU eviction that never evicts pinned
// upcoming BroadcastUnit files.
type LookaheadCache struct {
	mu         sync.Mutex
	rootDir    string
	maxBytes   int64
	totalBytes int64
	entries    map[string]*cacheEntry
}

type cacheEntry struct {
	relKey     string
	localPath  string
	sizeBytes  int64
	lastUsedAt time.Time
	pinned     bool
}

func NewLookaheadCache(rootDir string, maxBytes int64) (*LookaheadCache, error) {
	if maxBytes <= 0 {
		maxBytes = 2 * 1024 * 1024 * 1024 // Default 2 GiB bounded local cache
	}
	if err := os.MkdirAll(rootDir, 0o750); err != nil {
		return nil, err
	}
	return &LookaheadCache{
		rootDir:  filepath.Clean(rootDir),
		maxBytes: maxBytes,
		entries:  make(map[string]*cacheEntry),
	}, nil
}

// Prefetch atomically downloads `remoteRelPath` from `backend` into the local cache
// (or refreshes its LRU timestamp if already cached), sets its pin state, and runs
// bounded LRU eviction on unpinned entries if `totalBytes > maxBytes`.
func (c *LookaheadCache) Prefetch(
	ctx context.Context,
	locationName string,
	backend RemoteBackend,
	remoteRelPath string,
	pin bool,
) (string, error) {
	cleanLoc := sanitizeSegment(locationName)
	cleanRel := filepath.Clean(filepath.FromSlash(strings.TrimLeft(strings.ReplaceAll(remoteRelPath, "\\", "/"), "/")))
	if cleanRel == "." || strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", errors.New("cache: invalid relative path")
	}

	localTarget := filepath.Join(c.rootDir, cleanLoc, cleanRel)
	if !strings.HasPrefix(localTarget, c.rootDir+string(os.PathSeparator)) {
		return "", errors.New("cache: path escapes cache root")
	}
	relKey := cleanLoc + ":" + filepath.ToSlash(cleanRel)

	c.mu.Lock()
	if existing, ok := c.entries[relKey]; ok {
		if st, err := os.Stat(existing.localPath); err == nil && st.Size() == existing.sizeBytes {
			existing.lastUsedAt = time.Now().UTC()
			existing.pinned = pin
			c.mu.Unlock()
			return existing.localPath, nil
		}
		c.totalBytes -= existing.sizeBytes
		delete(c.entries, relKey)
	}
	c.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(localTarget), 0o750); err != nil {
		return "", err
	}
	tmpPath := localTarget + ".part"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o640)
	if err != nil {
		return "", err
	}
	written, dlErr := backend.Download(ctx, filepath.ToSlash(cleanRel), f)
	closeErr := f.Close()
	if dlErr != nil || closeErr != nil {
		_ = os.Remove(tmpPath)
		if dlErr != nil {
			return "", dlErr
		}
		return "", closeErr
	}
	if err := os.Rename(tmpPath, localTarget); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("cache atomic rename: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if prev, ok := c.entries[relKey]; ok {
		c.totalBytes -= prev.sizeBytes
	}
	c.entries[relKey] = &cacheEntry{
		relKey:     relKey,
		localPath:  localTarget,
		sizeBytes:  written,
		lastUsedAt: time.Now().UTC(),
		pinned:     pin,
	}
	c.totalBytes += written
	c.evictUnpinnedLocked()
	return localTarget, nil
}

// SetPinned updates whether a cached file is currently pinned for an active/next BroadcastUnit.
func (c *LookaheadCache) SetPinned(locationName, remoteRelPath string, pin bool) {
	cleanLoc := sanitizeSegment(locationName)
	cleanRel := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimLeft(strings.ReplaceAll(remoteRelPath, "\\", "/"), "/"))))
	relKey := cleanLoc + ":" + cleanRel

	c.mu.Lock()
	defer c.mu.Unlock()
	if ent, ok := c.entries[relKey]; ok {
		ent.pinned = pin
	}
	if !pin {
		c.evictUnpinnedLocked()
	}
}

func (c *LookaheadCache) TotalBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.totalBytes
}

func (c *LookaheadCache) evictUnpinnedLocked() {
	if c.totalBytes <= c.maxBytes {
		return
	}
	var candidates []*cacheEntry
	for _, ent := range c.entries {
		if !ent.pinned {
			candidates = append(candidates, ent)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].lastUsedAt.Before(candidates[j].lastUsedAt)
	})
	for _, victim := range candidates {
		if c.totalBytes <= c.maxBytes {
			break
		}
		_ = os.Remove(victim.localPath)
		c.totalBytes -= victim.sizeBytes
		delete(c.entries, victim.relKey)
	}
}

func sanitizeSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "default"
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
