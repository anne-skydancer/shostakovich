// SPDX-License-Identifier: GPL-3.0-only

package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestEnqueueCoalescedKeepsOnePendingScanPerStation(t *testing.T) {
	ctx := context.Background()
	backend, err := OpenLocalJobBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	start := time.Now().UTC()
	var firstID int64
	// 1,000 SFTP file closes for the same station within a few seconds.
	for i := range 1000 {
		runAt := start.Add(time.Duration(i)*time.Millisecond + 5*time.Second)
		id, err := backend.EnqueueCoalesced(ctx, "default", JobKindLibraryScan, map[string]string{"station": "classical"}, runAt, 3)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = id
		} else if id != firstID {
			t.Fatalf("close %d created job %d, want it coalesced into %d", i, id, firstID)
		}
	}
	// A different station gets its own job.
	otherID, err := backend.EnqueueCoalesced(ctx, "default", JobKindLibraryScan, map[string]string{"station": "jazz"}, start, 3)
	if err != nil {
		t.Fatal(err)
	}
	if otherID == firstID {
		t.Fatal("different stations must not coalesce")
	}

	backend.mu.Lock()
	pending := 0
	var runAt time.Time
	for _, j := range backend.jobs {
		if j.Kind == JobKindLibraryScan && j.State == JobReady {
			pending++
			if j.ID == firstID {
				runAt = j.RunAt
			}
		}
	}
	backend.mu.Unlock()
	if pending != 2 {
		t.Fatalf("pending scans = %d, want 2 (one per station)", pending)
	}
	// Debounced to the last change, i.e. about 6 s after start.
	if want := start.Add(999*time.Millisecond + 5*time.Second); !runAt.Equal(want) {
		t.Fatalf("coalesced run_at = %v, want %v", runAt, want)
	}

	// Once the job has been claimed, a new change queues a fresh scan.
	job, err := backend.ClaimNext(ctx, "default", start.Add(time.Minute))
	if err != nil || job == nil {
		t.Fatalf("ClaimNext: %v, %v", job, err)
	}
	var claimed struct {
		Station string `json:"station"`
	}
	if err := json.Unmarshal(job.Payload, &claimed); err != nil {
		t.Fatal(err)
	}
	id, err := backend.EnqueueCoalesced(ctx, "default", JobKindLibraryScan, map[string]string{"station": claimed.Station}, start, 3)
	if err != nil {
		t.Fatal(err)
	}
	if id == job.ID {
		t.Fatal("a running job must not absorb new changes")
	}
}

func TestEnqueueCoalescedNeverDelaysPastCeiling(t *testing.T) {
	ctx := context.Background()
	backend, err := OpenLocalJobBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := backend.EnqueueCoalesced(ctx, "default", JobKindLibraryScan, map[string]string{"station": "s"}, time.Now().UTC(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backend.EnqueueCoalesced(ctx, "default", JobKindLibraryScan, map[string]string{"station": "s"}, time.Now().UTC().Add(time.Hour), 3); err != nil {
		t.Fatal(err)
	}
	j, ok := backend.InspectJob(id)
	if !ok {
		t.Fatal("job vanished")
	}
	if ceiling := j.CreatedAt.Add(CoalesceMaxDelay); j.RunAt.After(ceiling) {
		t.Fatalf("run_at %v pushed past ceiling %v", j.RunAt, ceiling)
	}
}

func TestFinishedJobsArePurgedAfterRetention(t *testing.T) {
	backend, err := OpenLocalJobBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-8 * 24 * time.Hour)
	backend.mu.Lock()
	backend.jobs = []Job{
		{ID: 1, QueueName: "default", Kind: "k", State: JobCompleted, RunAt: old},
		{ID: 2, QueueName: "default", Kind: "k", State: JobFailed, RunAt: old},
		{ID: 3, QueueName: "default", Kind: "k", State: JobCompleted, RunAt: time.Now().UTC()},
	}
	if err := backend.saveLocked(); err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, j := range backend.jobs {
		ids = append(ids, j.ID)
	}
	backend.mu.Unlock()
	if len(ids) != 2 || ids[0] != 2 || ids[1] != 3 {
		t.Fatalf("kept jobs %v, want [2 3] (old completed purged, failed kept 30 days)", ids)
	}
}
