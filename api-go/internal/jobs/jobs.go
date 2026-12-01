// Package jobs is a small persistent job queue, run in-process.
//
// Jobs live in the jobs table, so they survive restarts. One worker loop runs
// inside the API process; that is safe because the API is exactly one
// replica, and the claim is a single atomic UPDATE anyway.
//
// A job runs inside the overnight window (when slow, strong models are
// acceptable), or once its deadline has passed, so nothing waits forever.
// A claimed job holds a lease; if the process dies mid-job the lease expires
// and the job is picked up again.
package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

const (
	Lease       = 10 * time.Minute
	MaxAttempts = 3
	Poll        = time.Minute

	ScheduleKey = "refine_schedule"
)

// RetryLater is not a failure: run again after Delay without spending an
// attempt (e.g. the user's monthly AI limit is used up).
type RetryLater struct {
	Reason string
	Delay  time.Duration
}

func (r *RetryLater) Error() string { return r.Reason }

type Job struct {
	ID        int64
	Kind      string
	Payload   json.RawMessage
	UserID    string
	AccountID *int64
	Attempts  int
}

type Handler func(ctx context.Context, j Job) error

// Schedule is when the overnight pass may run.
type Schedule struct {
	Window   string `json:"window"`   // "01:00-06:00"
	Timezone string `json:"timezone"` // IANA name
}

type Queue struct {
	DB              *sql.DB
	Handlers        map[string]Handler
	DefaultSchedule Schedule
	DeadlineAfter   time.Duration
	Log             *slog.Logger
	Now             func() time.Time
}

func (q *Queue) now() time.Time {
	if q.Now != nil {
		return q.Now().UTC()
	}
	return time.Now().UTC()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// Enqueue adds a job; it may run in the next window, and must run by the
// deadline.
func (q *Queue) Enqueue(ctx context.Context, kind string, payload any, userID string, accountID *int64) (int64, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	now := q.now()
	after := q.DeadlineAfter
	if after == 0 {
		after = 48 * time.Hour
	}
	res, err := q.DB.ExecContext(ctx, `INSERT INTO jobs (kind, payload, user_id, account_id, not_before, deadline, created_at)
		VALUES (?, ?, NULLIF(?, ''), ?, ?, ?, ?)`, kind, string(body), userID, accountID, ts(now), ts(now.Add(after)), ts(now))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// ---------------------------------------------------------------- window --

func parseHM(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, err
	}
	return t.Hour()*60 + t.Minute(), nil
}

// Validate says why a schedule is invalid, or "".
func (s Schedule) Validate() string {
	a, b, ok := strings.Cut(s.Window, "-")
	start, err1 := parseHM(a)
	end, err2 := parseHM(b)
	if !ok || err1 != nil || err2 != nil {
		return "Window must look like 01:00-06:00"
	}
	if start == end {
		return "Window start and end must differ"
	}
	if _, err := time.LoadLocation(s.Timezone); err != nil || s.Timezone == "" || s.Timezone == "Local" {
		return fmt.Sprintf("Unknown time zone %q; use a name like America/Denver", s.Timezone)
	}
	return ""
}

// Open reports whether the window is open at now.
func (s Schedule) Open(now time.Time) bool {
	loc, err := time.LoadLocation(s.Timezone)
	if err != nil {
		loc = time.UTC
	}
	a, b, _ := strings.Cut(s.Window, "-")
	start, err1 := parseHM(a)
	end, err2 := parseHM(b)
	if err1 != nil || err2 != nil {
		return false
	}
	local := now.In(loc)
	m := local.Hour()*60 + local.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end // crosses midnight
}

// Schedule is the saved schedule, else the default.
func (q *Queue) Schedule(ctx context.Context) (Schedule, error) {
	var v string
	err := q.DB.QueryRowContext(ctx, `SELECT value FROM app_settings WHERE key = ?`, ScheduleKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return q.DefaultSchedule, nil
	}
	if err != nil {
		return Schedule{}, err
	}
	var s Schedule
	if err := json.Unmarshal([]byte(v), &s); err != nil || s.Validate() != "" {
		return q.DefaultSchedule, nil
	}
	return s, nil
}

func (q *Queue) SetSchedule(ctx context.Context, s Schedule) error {
	b, _ := json.Marshal(s)
	_, err := q.DB.ExecContext(ctx, `INSERT INTO app_settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, ScheduleKey, string(b))
	return err
}

// ----------------------------------------------------------------- claim --

// Claim atomically takes the next runnable job, or returns nil.
func (q *Queue) Claim(ctx context.Context, now time.Time, windowOpen bool) (*Job, error) {
	cond := `(status = 'pending' OR (status = 'running' AND locked_until < ?)) AND not_before <= ?`
	args := []any{ts(now), ts(now)}
	if !windowOpen {
		cond += ` AND deadline <= ?`
		args = append(args, ts(now))
	}
	// One statement both picks and takes the job, so two workers (which
	// should never exist) still could not take the same one.
	row := q.DB.QueryRowContext(ctx, `UPDATE jobs SET status = 'running', locked_until = ?, attempts = attempts + 1,
		started_at = ? WHERE id = (SELECT id FROM jobs WHERE `+cond+` ORDER BY deadline, id LIMIT 1)
		RETURNING id, kind, payload, COALESCE(user_id, ''), account_id, attempts`,
		append([]any{ts(now.Add(Lease)), ts(now)}, args...)...)
	var j Job
	var payload string
	var acct sql.NullInt64
	err := row.Scan(&j.ID, &j.Kind, &payload, &j.UserID, &acct, &j.Attempts)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	j.Payload = json.RawMessage(payload)
	if acct.Valid {
		j.AccountID = &acct.Int64
	}
	return &j, nil
}

func (q *Queue) finish(ctx context.Context, id int64, set string, args ...any) {
	if _, err := q.DB.ExecContext(ctx, `UPDATE jobs SET `+set+`, locked_until = NULL WHERE id = ?`, append(args, id)...); err != nil {
		q.Log.Error("jobs: could not record a job's outcome", "job", id, "err", err)
	}
}

// RunOne runs at most one job and reports whether one ran.
func (q *Queue) RunOne(ctx context.Context) (bool, error) {
	now := q.now()
	sched, err := q.Schedule(ctx)
	if err != nil {
		return false, err
	}
	j, err := q.Claim(ctx, now, sched.Open(now))
	if err != nil || j == nil {
		return false, err
	}
	h := q.Handlers[j.Kind]
	if h == nil {
		err = fmt.Errorf("no handler for job kind %q", j.Kind)
	} else {
		err = safeRun(ctx, h, *j)
	}
	var later *RetryLater
	switch {
	case err == nil:
		q.finish(ctx, j.ID, `status = 'done', finished_at = ?, last_error = NULL`, ts(q.now()))
	case errors.As(err, &later):
		q.finish(ctx, j.ID, `status = 'pending', attempts = attempts - 1, not_before = ?, last_error = ?`,
			ts(q.now().Add(later.Delay)), trunc(later.Reason))
		q.Log.Info("job deferred", "job", j.ID, "reason", later.Reason)
	default:
		final := j.Attempts >= MaxAttempts
		status := "pending"
		var finished any
		if final {
			status, finished = "failed", ts(q.now())
		}
		// Backoff between attempts: 5, then 20 minutes.
		backoff := time.Duration(5*(1<<(2*(j.Attempts-1)))) * time.Minute
		q.finish(ctx, j.ID, `status = ?, not_before = ?, last_error = ?, finished_at = ?`,
			status, ts(q.now().Add(backoff)), trunc(err.Error()), finished)
		q.Log.Warn("job failed", "job", j.ID, "kind", j.Kind, "attempt", j.Attempts, "err", err)
	}
	return true, nil
}

// safeRun turns a handler panic into an error, so one bad job can't stop
// the worker.
func safeRun(ctx context.Context, h Handler, j Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	return h(ctx, j)
}

func trunc(s string) string {
	if len(s) > 500 {
		return s[:500]
	}
	return s
}

// Work runs jobs until ctx ends.
func (q *Queue) Work(ctx context.Context) {
	s, _ := q.Schedule(ctx)
	q.Log.Info("jobs: worker started", "window", s.Window, "timezone", s.Timezone)
	for {
		for {
			ran, err := q.RunOne(ctx)
			if err != nil {
				q.Log.Error("jobs: unexpected error", "err", err)
			}
			if !ran || ctx.Err() != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(Poll):
		}
	}
}

// Counts is jobs per status.
func (q *Queue) Counts(ctx context.Context) (map[string]int, error) {
	rows, err := q.DB.QueryContext(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[st] = n
	}
	return out, rows.Err()
}

// RunPendingNow makes every pending job due immediately (an admin's "run now").
func (q *Queue) RunPendingNow(ctx context.Context) (int64, error) {
	now := ts(q.now())
	res, err := q.DB.ExecContext(ctx, `UPDATE jobs SET deadline = ?, not_before = ? WHERE status = 'pending'`, now, now)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
