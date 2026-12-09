// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
)

func TestWriteFileAtomicConcurrentWritersNeverTruncate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "snapshot.json")
	const writers = 50
	payload := func(i int) []byte {
		return bytes.Repeat([]byte(fmt.Sprintf("%02d", i)), 64*1024) // 128 KiB each
	}

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := WriteFileAtomic(path, payload(i), 0o640, 0o755); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		// Windows refuses to rename over a file another goroutine is renaming
		// at the same instant; POSIX rename is atomic and must never fail.
		if runtime.GOOS != "windows" {
			t.Fatalf("WriteFileAtomic: %v", err)
		}
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 128*1024 {
		t.Fatalf("file has %d bytes, want %d (truncated or interleaved write)", len(got), 128*1024)
	}
	if !bytes.Equal(got, bytes.Repeat(got[:2], 64*1024)) {
		t.Fatal("file mixes content from more than one writer")
	}

	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".*.tmp"))
	if len(leftovers) != 0 {
		t.Fatalf("temporary files left behind: %v", leftovers)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0o640 {
			t.Fatalf("mode %o, want 640", fi.Mode().Perm())
		}
	}
}
