// Package audit records security-relevant events in an append-only table
// (database triggers refuse UPDATE and DELETE).
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type Event struct {
	ID         int64           `json:"id"`
	At         time.Time       `json:"at"`
	ActorID    *string         `json:"actor_id"`
	Action     string          `json:"action"`
	TargetType *string         `json:"target_type"`
	TargetID   *string         `json:"target_id"`
	IP         *string         `json:"ip"`
	Detail     json.RawMessage `json:"detail"`
}

type Log struct{ DB *sql.DB }

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Record writes one event. Pass a *sql.Tx as ex to commit it together with
// the change it describes. detail must not contain secrets.
func Record(ctx context.Context, ex execer, actor, action, targetType, targetID, ip string, detail map[string]any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	b, _ := json.Marshal(detail)
	_, err := ex.ExecContext(ctx, `INSERT INTO audit_log (at, actor_id, action, target_type, target_id, ip, detail)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, time.Now().UTC().Format(time.RFC3339Nano), null(actor), action,
		null(targetType), null(targetID), null(ip), string(b))
	return err
}

// Recent returns the newest events first.
func (l Log) Recent(ctx context.Context, limit int, action string) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	q := `SELECT id, at, actor_id, action, target_type, target_id, ip, detail FROM audit_log`
	args := []any{}
	if action != "" {
		q += ` WHERE action = ?`
		args = append(args, action)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := l.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var at, detail string
		if err := rows.Scan(&e.ID, &at, &e.ActorID, &e.Action, &e.TargetType, &e.TargetID, &e.IP, &detail); err != nil {
			return nil, err
		}
		e.At, _ = time.Parse(time.RFC3339Nano, at)
		e.Detail = json.RawMessage(detail)
		out = append(out, e)
	}
	return out, rows.Err()
}
