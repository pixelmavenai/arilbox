package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pixelmavenai/arilbox/internal/db"
)

// Store persists jobs and their events.
type Store interface {
	CreateJob(ctx context.Context, j Job) error
	SaveJob(ctx context.Context, j Job) error
	AppendEvent(ctx context.Context, jobID string, e Event) error
	GetJob(ctx context.Context, id string) (Job, error)
	ListJobs(ctx context.Context, limit int) ([]Job, error)
	Events(ctx context.Context, jobID string, afterSeq int64) ([]Event, error)
	// FailUnfinished marks every queued or running job failed with code and
	// message, returning how many were changed.
	FailUnfinished(ctx context.Context, code, message string, now time.Time) (int, error)
}

// SQLStore is a Store backed by the Arilbox SQLite database.
type SQLStore struct {
	db *sql.DB
}

var _ Store = (*SQLStore)(nil)

// NewSQLStore returns a Store using conn (opened by package db).
func NewSQLStore(conn *sql.DB) *SQLStore { return &SQLStore{db: conn} }

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return db.FormatTime(*t)
}

// CreateJob inserts a new job.
func (s *SQLStore) CreateJob(ctx context.Context, j Job) error {
	steps, err := json.Marshal(j.Steps)
	if err != nil {
		return fmt.Errorf("encode steps: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO jobs (id, kind, target, status, steps, error_code, error_step, error, created_at, started_at, finished_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		j.ID, string(j.Kind), j.Target, string(j.Status), string(steps), j.ErrorCode, j.ErrorStep, j.Error,
		db.FormatTime(j.CreatedAt), nullTime(j.StartedAt), nullTime(j.FinishedAt))
	if err != nil {
		return fmt.Errorf("insert job %s: %w", j.ID, err)
	}
	return nil
}

// SaveJob updates a job's mutable fields.
func (s *SQLStore) SaveJob(ctx context.Context, j Job) error {
	steps, err := json.Marshal(j.Steps)
	if err != nil {
		return fmt.Errorf("encode steps: %w", err)
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE jobs SET status = ?, steps = ?, error_code = ?, error_step = ?, error = ?, started_at = ?, finished_at = ?
		WHERE id = ?`,
		string(j.Status), string(steps), j.ErrorCode, j.ErrorStep, j.Error,
		nullTime(j.StartedAt), nullTime(j.FinishedAt), j.ID)
	if err != nil {
		return fmt.Errorf("update job %s: %w", j.ID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("update job %s: %w", j.ID, ErrNotFound)
	}
	return nil
}

// AppendEvent stores one event.
func (s *SQLStore) AppendEvent(ctx context.Context, jobID string, e Event) error {
	data, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("encode event: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO job_events (job_id, seq, type, data, time) VALUES (?, ?, ?, ?, ?)`,
		jobID, e.Seq, string(e.Type), string(data), db.FormatTime(e.Time))
	if err != nil {
		return fmt.Errorf("insert event %s/%d: %w", jobID, e.Seq, err)
	}
	return nil
}

const jobColumns = `id, kind, target, status, steps, error_code, error_step, error, created_at, started_at, finished_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(row rowScanner) (Job, error) {
	var (
		j                   Job
		kind, status, steps string
		created             string
		started, finished   sql.NullString
	)
	if err := row.Scan(&j.ID, &kind, &j.Target, &status, &steps, &j.ErrorCode, &j.ErrorStep, &j.Error,
		&created, &started, &finished); err != nil {
		return Job{}, err
	}
	j.Kind, j.Status = Kind(kind), Status(status)
	if err := json.Unmarshal([]byte(steps), &j.Steps); err != nil {
		return Job{}, fmt.Errorf("decode steps of job %s: %w", j.ID, err)
	}
	var err error
	if j.CreatedAt, err = db.ParseTime(created); err != nil {
		return Job{}, err
	}
	for _, p := range []struct {
		src sql.NullString
		dst **time.Time
	}{{started, &j.StartedAt}, {finished, &j.FinishedAt}} {
		if p.src.Valid {
			t, err := db.ParseTime(p.src.String)
			if err != nil {
				return Job{}, err
			}
			*p.dst = &t
		}
	}
	return j, nil
}

// GetJob returns one job or ErrNotFound.
func (s *SQLStore) GetJob(ctx context.Context, id string) (Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job %s: %w", id, err)
	}
	return j, nil
}

// ListJobs returns the most recent jobs, newest first.
func (s *SQLStore) ListJobs(ctx context.Context, limit int) ([]Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs ORDER BY created_at DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("list jobs: %w", err)
		}
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	return out, nil
}

// Events returns a job's events with seq > afterSeq, in order.
func (s *SQLStore) Events(ctx context.Context, jobID string, afterSeq int64) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT data FROM job_events WHERE job_id = ? AND seq > ? ORDER BY seq`, jobID, afterSeq)
	if err != nil {
		return nil, fmt.Errorf("list events of %s: %w", jobID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []Event
	for rows.Next() {
		var data string
		if err := rows.Scan(&data); err != nil {
			return nil, fmt.Errorf("list events of %s: %w", jobID, err)
		}
		var e Event
		if err := json.Unmarshal([]byte(data), &e); err != nil {
			return nil, fmt.Errorf("decode event of %s: %w", jobID, err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list events of %s: %w", jobID, err)
	}
	return out, nil
}

// FailUnfinished implements Store. Running steps are marked failed too.
func (s *SQLStore) FailUnfinished(ctx context.Context, code, message string, now time.Time) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE status IN (?, ?)`,
		string(StatusQueued), string(StatusRunning))
	if err != nil {
		return 0, fmt.Errorf("find unfinished jobs: %w", err)
	}
	var unfinished []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			_ = rows.Close()
			return 0, err
		}
		unfinished = append(unfinished, j)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	for _, j := range unfinished {
		for i := range j.Steps {
			if j.Steps[i].Status == StepRunning {
				j.Steps[i].Status = StepFailed
				j.Steps[i].FinishedAt = &now
			}
		}
		steps, err := json.Marshal(j.Steps)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE jobs SET status = ?, steps = ?, error_code = ?, error = ?, finished_at = ? WHERE id = ?`,
			string(StatusFailed), string(steps), code, message, db.FormatTime(now), j.ID); err != nil {
			return 0, fmt.Errorf("fail job %s: %w", j.ID, err)
		}
		var maxSeq int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) FROM job_events WHERE job_id = ?`, j.ID).Scan(&maxSeq); err != nil {
			return 0, err
		}
		ev := Event{Seq: maxSeq + 1, Type: EventJobFinished, Time: now, Status: string(StatusFailed), Code: code, Message: message}
		data, _ := json.Marshal(ev)
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_events (job_id, seq, type, data, time) VALUES (?, ?, ?, ?, ?)`,
			j.ID, ev.Seq, string(ev.Type), string(data), db.FormatTime(now)); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return len(unfinished), nil
}
