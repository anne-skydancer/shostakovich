// SPDX-License-Identifier: GPL-3.0-only

package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/anne-skydancer/shostakovich/control/internal/fsutil"
)

// Standard background job kinds replacing Redis + Supervisor workers.
const (
	JobKindLibraryScan   = "library.scan"
	JobKindStorageVerify = "storage.verify"
)

// Retention for finished jobs. Completed jobs are only kept for inspection;
// failed jobs are kept longer so an operator can see why they failed.
const (
	completedJobRetention = 7 * 24 * time.Hour
	failedJobRetention    = 30 * 24 * time.Hour
)

// CoalesceMaxDelay bounds how far EnqueueCoalesced may keep pushing back a
// pending job: a continuous stream of uploads still gets scanned at least
// once per this interval.
const CoalesceMaxDelay = 60 * time.Second

// JobState mirrors background_jobs.state in 0001_initial_schema.sql.
type JobState string

const (
	JobReady     JobState = "ready"
	JobRunning   JobState = "running"
	JobCompleted JobState = "completed"
	JobFailed    JobState = "failed"
)

// Job represents one transactional background task.
type Job struct {
	ID          int64           `json:"id"`
	QueueName   string          `json:"queue_name"`
	Kind        string          `json:"job_kind"`
	Payload     json.RawMessage `json:"payload_json"`
	State       JobState        `json:"state"`
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"max_attempts"`
	RunAt       time.Time       `json:"run_at"`
	LockedAt    *time.Time      `json:"locked_at,omitempty"`
	LastError   string          `json:"last_error,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
}

// JobBackend abstracts PostgreSQL FOR UPDATE SKIP LOCKED and crash-safe local-file
// job queues behind identical semantics.
type JobBackend interface {
	Enqueue(ctx context.Context, queueName string, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error)
	ClaimNext(ctx context.Context, queueName string, now time.Time) (*Job, error)
	Complete(ctx context.Context, jobID int64) error
	FailOrRetry(ctx context.Context, jobID int64, errMsg string, nextRetryAt time.Time) error
	// EnqueueCoalesced behaves like Enqueue unless a job with the same queue,
	// kind and payload is still waiting to run. In that case no new job is
	// added: the waiting job's run time moves to runAt (debounce), but never
	// later than CoalesceMaxDelay after that job was created.
	EnqueueCoalesced(ctx context.Context, queueName string, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error)
}

// PostgresJobBackend implements JobBackend against PostgreSQL's background_jobs
// table using `FOR UPDATE SKIP LOCKED`.
type PostgresJobBackend struct {
	conn *sql.DB
}

func NewPostgresJobBackend(conn *sql.DB) *PostgresJobBackend {
	return &PostgresJobBackend{conn: conn}
}

func (p *PostgresJobBackend) Enqueue(ctx context.Context, queueName, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error) {
	if queueName == "" {
		queueName = "default"
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	raw, err := marshalJobPayload(payload)
	if err != nil {
		return 0, err
	}

	var id int64
	err = p.conn.QueryRowContext(ctx, `
		INSERT INTO background_jobs (queue_name, job_kind, payload_json, state, attempts, max_attempts, run_at)
		VALUES ($1, $2, $3::jsonb, 'ready', 0, $4, $5)
		RETURNING id
	`, queueName, kind, string(raw), maxAttempts, runAt).Scan(&id)
	return id, err
}

func (p *PostgresJobBackend) EnqueueCoalesced(ctx context.Context, queueName, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error) {
	if queueName == "" {
		queueName = "default"
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	raw, err := marshalJobPayload(payload)
	if err != nil {
		return 0, err
	}
	var id int64
	err = p.conn.QueryRowContext(ctx, `
		UPDATE background_jobs
		SET run_at = LEAST(GREATEST(run_at, $4), created_at + make_interval(secs => $5))
		WHERE id = (
			SELECT id FROM background_jobs
			WHERE queue_name = $1 AND job_kind = $2 AND state = 'ready' AND payload_json = $3::jsonb
			ORDER BY id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING id
	`, queueName, kind, string(raw), runAt, CoalesceMaxDelay.Seconds()).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	return p.Enqueue(ctx, queueName, kind, json.RawMessage(raw), runAt, maxAttempts)
}

func (p *PostgresJobBackend) ClaimNext(ctx context.Context, queueName string, now time.Time) (*Job, error) {
	if queueName == "" {
		queueName = "default"
	}
	// Purge finished jobs past their retention window.
	_, _ = p.conn.ExecContext(ctx, `
		DELETE FROM background_jobs
		WHERE queue_name = $1
		  AND ((state = 'completed' AND run_at < $2) OR (state = 'failed' AND run_at < $3))
	`, queueName, now.Add(-completedJobRetention), now.Add(-failedJobRetention))
	// Reap stale running jobs locked >15 minutes ago (e.g. after power loss) before claiming.
	_, _ = p.conn.ExecContext(ctx, `
		UPDATE background_jobs
		SET state = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'ready' END,
		    locked_at = NULL,
		    last_error = COALESCE(last_error, '') || ' [reaped stale lock]'
		WHERE queue_name = $1 AND state = 'running' AND locked_at < $2
	`, queueName, now.Add(-15*time.Minute))

	var j Job
	var payloadStr string
	var lockedAt time.Time
	var lastErr sql.NullString

	err := p.conn.QueryRowContext(ctx, `
		UPDATE background_jobs
		SET state = 'running',
		    attempts = attempts + 1,
		    locked_at = $2
		WHERE id = (
			SELECT id
			FROM background_jobs
			WHERE queue_name = $1
			  AND state = 'ready'
			  AND run_at <= $2
			ORDER BY run_at ASC, id ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		RETURNING id, queue_name, job_kind, payload_json::text, state, attempts, max_attempts, run_at, locked_at, last_error, created_at
	`, queueName, now).Scan(
		&j.ID, &j.QueueName, &j.Kind, &payloadStr, &j.State,
		&j.Attempts, &j.MaxAttempts, &j.RunAt, &lockedAt, &lastErr, &j.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.Payload = json.RawMessage(payloadStr)
	j.LockedAt = &lockedAt
	j.LastError = lastErr.String
	return &j, nil
}

func (p *PostgresJobBackend) Complete(ctx context.Context, jobID int64) error {
	_, err := p.conn.ExecContext(ctx, `
		UPDATE background_jobs
		SET state = 'completed', locked_at = NULL
		WHERE id = $1
	`, jobID)
	return err
}

func (p *PostgresJobBackend) FailOrRetry(ctx context.Context, jobID int64, errMsg string, nextRetryAt time.Time) error {
	_, err := p.conn.ExecContext(ctx, `
		UPDATE background_jobs
		SET state = CASE WHEN attempts >= max_attempts THEN 'failed' ELSE 'ready' END,
		    run_at = CASE WHEN attempts >= max_attempts THEN run_at ELSE $3 END,
		    locked_at = NULL,
		    last_error = $2
		WHERE id = $1
	`, jobID, errMsg, nextRetryAt)
	return err
}

// LocalJobBackend provides an atomic disk-persisted JobBackend (`background_jobs.json`)
// with identical retry/backoff and SKIP LOCKED semantics when running without an external DB.
type LocalJobBackend struct {
	mu       sync.Mutex
	filePath string
	nextID   int64
	jobs     []Job
}

func OpenLocalJobBackend(dataDir string) (*LocalJobBackend, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	fp := filepath.Join(dataDir, "background_jobs.json")
	b := &LocalJobBackend{filePath: fp, nextID: 1}
	if raw, err := os.ReadFile(fp); err == nil {
		_ = json.Unmarshal(raw, &b.jobs)
		for _, j := range b.jobs {
			if j.ID >= b.nextID {
				b.nextID = j.ID + 1
			}
		}
	}
	return b, nil
}

func (l *LocalJobBackend) Enqueue(_ context.Context, queueName, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error) {
	if queueName == "" {
		queueName = "default"
	}
	if maxAttempts <= 0 {
		maxAttempts = 5
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	raw, err := marshalJobPayload(payload)
	if err != nil {
		return 0, err
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	id := l.nextID
	l.nextID++
	l.jobs = append(l.jobs, Job{
		ID:          id,
		QueueName:   queueName,
		Kind:        kind,
		Payload:     raw,
		State:       JobReady,
		Attempts:    0,
		MaxAttempts: maxAttempts,
		RunAt:       runAt,
		CreatedAt:   time.Now().UTC(),
	})
	if err := l.saveLocked(); err != nil {
		return 0, err
	}
	return id, nil
}

func (l *LocalJobBackend) EnqueueCoalesced(ctx context.Context, queueName, kind string, payload any, runAt time.Time, maxAttempts int) (int64, error) {
	if queueName == "" {
		queueName = "default"
	}
	if runAt.IsZero() {
		runAt = time.Now().UTC()
	}
	raw, err := marshalJobPayload(payload)
	if err != nil {
		return 0, err
	}

	l.mu.Lock()
	for i := range l.jobs {
		j := &l.jobs[i]
		if j.QueueName != queueName || j.Kind != kind || j.State != JobReady || !jsonEqual(j.Payload, raw) {
			continue
		}
		newRunAt := runAt
		if j.RunAt.After(newRunAt) {
			newRunAt = j.RunAt
		}
		if ceiling := j.CreatedAt.Add(CoalesceMaxDelay); newRunAt.After(ceiling) {
			newRunAt = ceiling
		}
		j.RunAt = newRunAt
		id := j.ID
		err := l.saveLocked()
		l.mu.Unlock()
		return id, err
	}
	l.mu.Unlock()
	return l.Enqueue(ctx, queueName, kind, json.RawMessage(raw), runAt, maxAttempts)
}

// jsonEqual compares two JSON documents by value (key order and spacing ignored).
func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if json.Unmarshal(a, &va) != nil || json.Unmarshal(b, &vb) != nil {
		return string(a) == string(b)
	}
	ca, _ := json.Marshal(va)
	cb, _ := json.Marshal(vb)
	return string(ca) == string(cb)
}

func (l *LocalJobBackend) ClaimNext(_ context.Context, queueName string, now time.Time) (*Job, error) {
	if queueName == "" {
		queueName = "default"
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	// Reap stale locks older than 15m
	for i := range l.jobs {
		if l.jobs[i].QueueName == queueName && l.jobs[i].State == JobRunning &&
			l.jobs[i].LockedAt != nil && l.jobs[i].LockedAt.Before(now.Add(-15*time.Minute)) {
			if l.jobs[i].Attempts >= l.jobs[i].MaxAttempts {
				l.jobs[i].State = JobFailed
			} else {
				l.jobs[i].State = JobReady
			}
			l.jobs[i].LockedAt = nil
		}
	}

	bestIdx := -1
	for i := range l.jobs {
		j := &l.jobs[i]
		if j.QueueName != queueName || j.State != JobReady || j.RunAt.After(now) {
			continue
		}
		if bestIdx < 0 || j.RunAt.Before(l.jobs[bestIdx].RunAt) ||
			(j.RunAt.Equal(l.jobs[bestIdx].RunAt) && j.ID < l.jobs[bestIdx].ID) {
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return nil, nil
	}

	locked := now
	l.jobs[bestIdx].State = JobRunning
	l.jobs[bestIdx].Attempts++
	l.jobs[bestIdx].LockedAt = &locked
	_ = l.saveLocked()

	claimed := l.jobs[bestIdx]
	return &claimed, nil
}

func (l *LocalJobBackend) Complete(_ context.Context, jobID int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	for i := range l.jobs {
		if l.jobs[i].ID == jobID {
			l.jobs[i].State = JobCompleted
			l.jobs[i].LockedAt = nil
			return l.saveLocked()
		}
	}
	return nil
}

func (l *LocalJobBackend) FailOrRetry(_ context.Context, jobID int64, errMsg string, nextRetryAt time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	for i := range l.jobs {
		if l.jobs[i].ID == jobID {
			l.jobs[i].LastError = errMsg
			l.jobs[i].LockedAt = nil
			if l.jobs[i].Attempts >= l.jobs[i].MaxAttempts {
				l.jobs[i].State = JobFailed
			} else {
				l.jobs[i].State = JobReady
				l.jobs[i].RunAt = nextRetryAt
			}
			return l.saveLocked()
		}
	}
	return nil
}

func (l *LocalJobBackend) InspectJob(jobID int64) (Job, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, j := range l.jobs {
		if j.ID == jobID {
			return j, true
		}
	}
	return Job{}, false
}

func (l *LocalJobBackend) saveLocked() error {
	// Drop finished jobs past their retention window.
	now := time.Now().UTC()
	kept := l.jobs[:0]
	for _, j := range l.jobs {
		if (j.State == JobCompleted && j.RunAt.Before(now.Add(-completedJobRetention))) ||
			(j.State == JobFailed && j.RunAt.Before(now.Add(-failedJobRetention))) {
			continue
		}
		kept = append(kept, j)
	}
	l.jobs = kept

	// Also bound completed jobs to the most recent 100 so the file stays compact.
	if len(l.jobs) > 400 {
		var trimmed []Job
		completedSeen := 0
		for i := len(l.jobs) - 1; i >= 0; i-- {
			if l.jobs[i].State == JobCompleted {
				completedSeen++
				if completedSeen > 100 {
					continue
				}
			}
			trimmed = append(trimmed, l.jobs[i])
		}
		for i, j := 0, len(trimmed)-1; i < j; i, j = i+1, j-1 {
			trimmed[i], trimmed[j] = trimmed[j], trimmed[i]
		}
		l.jobs = trimmed
	}

	raw, err := json.MarshalIndent(l.jobs, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(l.filePath, raw, 0o600, 0o750)
}

func marshalJobPayload(payload any) (json.RawMessage, error) {
	if payload == nil {
		return json.RawMessage(`{}`), nil
	}
	if raw, ok := payload.(json.RawMessage); ok {
		if len(raw) == 0 {
			return json.RawMessage(`{}`), nil
		}
		return raw, nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// JobHandler processes one claimed background job.
type JobHandler func(ctx context.Context, payload json.RawMessage) error

// Worker dispatches background jobs from a JobBackend to registered handlers.
type Worker struct {
	backend   JobBackend
	queueName string
	mu        sync.RWMutex
	handlers  map[string]JobHandler
}

func NewWorker(backend JobBackend, queueName string) *Worker {
	if queueName == "" {
		queueName = "default"
	}
	return &Worker{
		backend:   backend,
		queueName: queueName,
		handlers:  make(map[string]JobHandler),
	}
}

func (w *Worker) Register(kind string, h JobHandler) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.handlers[kind] = h
}

// ProcessNext claims and executes at most one ready job, returning (true, nil) if a job ran.
func (w *Worker) ProcessNext(ctx context.Context, now time.Time) (bool, error) {
	job, err := w.backend.ClaimNext(ctx, w.queueName, now)
	if err != nil || job == nil {
		return false, err
	}

	w.mu.RLock()
	h, ok := w.handlers[job.Kind]
	w.mu.RUnlock()

	if !ok {
		_ = w.backend.FailOrRetry(ctx, job.ID, fmt.Sprintf("no handler registered for %q", job.Kind), now.Add(30*time.Second))
		return true, nil
	}

	if runErr := h(ctx, job.Payload); runErr != nil {
		backoff := time.Duration(1<<uint(minInt(job.Attempts, 6))) * time.Second
		_ = w.backend.FailOrRetry(ctx, job.ID, runErr.Error(), now.Add(backoff))
		return true, nil
	}
	return true, w.backend.Complete(ctx, job.ID)
}

// RunLoop polls and drains ready background jobs until ctx is cancelled.
func (w *Worker) RunLoop(ctx context.Context, pollInterval time.Duration) {
	if pollInterval <= 0 {
		pollInterval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		for {
			if ctx.Err() != nil {
				return
			}
			ran, _ := w.ProcessNext(ctx, time.Now().UTC())
			if !ran {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
