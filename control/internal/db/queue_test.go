// SPDX-License-Identifier: GPL-3.0-only

package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/anne-skydancer/shostakovich/control/migrations"
)

func TestEmbeddedMigrationsIncludeBaselineAndPlaylists(t *testing.T) {
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) < 2 {
		t.Fatalf("expected at least 2 embedded SQL migrations, got %d", len(all))
	}
	if all[0].Version != "0001_initial_schema.sql" || all[1].Version != "0002_broadcast_unit_playlists.sql" {
		t.Fatalf("unexpected migration ordering: %q, %q", all[0].Version, all[1].Version)
	}
}

func TestJobQueueRetryBackoffTerminalFailureAndCompletion(t *testing.T) {
	ctx := context.Background()
	backend, err := OpenLocalJobBackend(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	worker := NewWorker(backend, "default")
	var scannedStations []string
	worker.Register(JobKindLibraryScan, func(_ context.Context, payload json.RawMessage) error {
		var p struct {
			Station string `json:"station"`
		}
		_ = json.Unmarshal(payload, &p)
		scannedStations = append(scannedStations, p.Station)
		return nil
	})

	attemptsSeen := 0
	worker.Register("flaky.job", func(_ context.Context, _ json.RawMessage) error {
		attemptsSeen++
		return errors.New("temporary storage timeout")
	})

	now := time.Date(2026, 12, 8, 3, 0, 0, 0, time.UTC)
	scanID, err := backend.Enqueue(ctx, "default", JobKindLibraryScan, map[string]string{"station": "classical"}, now, 3)
	if err != nil {
		t.Fatal(err)
	}
	flakyID, err := backend.Enqueue(ctx, "default", "flaky.job", nil, now, 2)
	if err != nil {
		t.Fatal(err)
	}

	// Drain at t = now -> scan completes; flaky fails attempt 1 and schedules retry in +2s
	if ran, err := worker.ProcessNext(ctx, now); !ran || err != nil {
		t.Fatalf("expected scan job to run: ran=%v err=%v", ran, err)
	}
	if ran, err := worker.ProcessNext(ctx, now); !ran || err != nil {
		t.Fatalf("expected flaky job attempt 1 to run: ran=%v err=%v", ran, err)
	}
	// Immediately at t = now, flaky job must NOT re-run before backoff expires
	if ran, _ := worker.ProcessNext(ctx, now); ran {
		t.Fatal("expected backoff to hold flaky job before nextRetryAt")
	}

	// Advance clock +5s -> attempt 2 runs and hits maxAttempts=2 -> terminal 'failed'
	if ran, _ := worker.ProcessNext(ctx, now.Add(5*time.Second)); !ran {
		t.Fatal("expected flaky job attempt 2 to run after backoff")
	}

	scanJob, _ := backend.InspectJob(scanID)
	flakyJob, _ := backend.InspectJob(flakyID)
	if scanJob.State != JobCompleted || len(scannedStations) != 1 || scannedStations[0] != "classical" {
		t.Fatalf("unexpected scanJob state: %+v, scanned=%v", scanJob, scannedStations)
	}
	if flakyJob.State != JobFailed || flakyJob.Attempts != 2 {
		t.Fatalf("expected flakyJob terminal failed after 2 attempts, got %+v", flakyJob)
	}
}
