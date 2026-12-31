package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hsa-app/internal/money"
)

// Reading is the part of an extraction a person compares and labels.
type Reading struct {
	Vendor     string     `json:"vendor"`
	Date       string     `json:"date"`  // YYYY-MM-DD
	Total      float64    `json:"total"` // qualified amount, dollars
	Status     string     `json:"status"`
	LineItems  []LineItem `json:"line_items"`
	Confidence *float64   `json:"confidence"`
}

type LineItem struct {
	Description  string  `json:"description"`
	Amount       float64 `json:"amount"`
	HSAQualified bool    `json:"hsa_qualified"`
	Reason       string  `json:"reason"`
}

// Extraction is one stored reading of a receipt.
type Extraction struct {
	ID            int64     `json:"id"`
	ReceiptID     int64     `json:"receipt_id"`
	Version       int       `json:"version"`
	Tier          string    `json:"tier"`
	ProviderKind  string    `json:"provider_kind"`
	Model         string    `json:"model"`
	PromptVersion string    `json:"prompt_version"`
	Result        Reading   `json:"result"`
	CostMicros    int64     `json:"cost_micros"`
	JobID         *int64    `json:"job_id"`
	CreatedAt     time.Time `json:"created_at"`
}

// AddExtraction stores the next version of a receipt's reading.
func (s Store) AddExtraction(ctx context.Context, e *Extraction) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := addExtraction(ctx, tx, e); err != nil {
		return err
	}
	return tx.Commit()
}

func addExtraction(ctx context.Context, tx *sql.Tx, e *Extraction) error {
	body, _ := json.Marshal(e.Result)
	e.CreatedAt = time.Now().UTC()
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM extractions WHERE receipt_id = ?`,
		e.ReceiptID).Scan(&e.Version); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO extractions (receipt_id, version, tier, provider_kind, model,
		prompt_version, result, cost_micros, job_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		e.ReceiptID, e.Version, e.Tier, e.ProviderKind, e.Model, e.PromptVersion, string(body), e.CostMicros, e.JobID,
		fmtTime(&e.CreatedAt))
	if err != nil {
		return err
	}
	e.ID, _ = res.LastInsertId()
	return nil
}

// Outcome is what a new reading does to its receipt.
type Outcome int

const (
	Keep    Outcome = iota // nothing: the reading is only kept
	Agree                  // the receipt's values now come from this reading
	Suggest                // attach it for a person to accept or dismiss
	Take                   // its values replace the receipt's
)

// Reconcile stores a reading made after upload and applies it. decide gets the
// receipt as it is now, not as it was before the reading, and fills in
// e.Result. For Take it also returns where the file is. It all happens in one
// write transaction, so nothing a person saves can fall in between, and only
// the fields an outcome is about are written: never used or deleted_at.
func (s Store) Reconcile(ctx context.Context, e *Extraction, decide func(now Receipt) (Outcome, string)) error {
	tx, err := s.DB.BeginTx(ctx, nil) // BEGIN IMMEDIATE, see db.Open
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now, err := scan(tx.QueryRowContext(ctx, `SELECT `+cols+` FROM receipts WHERE id = ?`, e.ReceiptID))
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	outcome, path := decide(now)
	if err := addExtraction(ctx, tx, e); err != nil {
		return err
	}
	switch outcome {
	case Agree:
		_, err = tx.ExecContext(ctx, `UPDATE receipts SET extraction_id = ?, confidence = ?,
			needs_review = CASE WHEN review_reason = 'low_confidence' THEN 0 ELSE needs_review END,
			review_reason = NULLIF(review_reason, 'low_confidence') WHERE id = ?`,
			e.ID, e.Result.Confidence, e.ReceiptID)
	case Suggest:
		body, _ := json.Marshal(e.Result)
		_, err = tx.ExecContext(ctx, `UPDATE receipts SET suggestion = ?, needs_review = 1,
			review_reason = 'suggestion' WHERE id = ?`, string(body), e.ReceiptID)
	case Take:
		total, _ := money.FromFloat(e.Result.Total)
		_, err = tx.ExecContext(ctx, `UPDATE receipts SET vendor = ?, total_cents = ?, date = ?, hsa_status = ?,
			image_path = ?, extraction_id = ?, confidence = ?, needs_review = 1, review_reason = 'refined' WHERE id = ?`,
			e.Result.Vendor, total, e.Result.Date, e.Result.Status, path, e.ID, e.Result.Confidence, e.ReceiptID)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

// Extractions returns every reading of a receipt, oldest first.
func (s Store) Extractions(ctx context.Context, receiptID int64) ([]Extraction, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, receipt_id, version, tier, provider_kind, model, prompt_version,
		result, cost_micros, job_id, created_at FROM extractions WHERE receipt_id = ? ORDER BY version`, receiptID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Extraction{}
	for rows.Next() {
		var e Extraction
		var body, created string
		var job sql.NullInt64
		if err := rows.Scan(&e.ID, &e.ReceiptID, &e.Version, &e.Tier, &e.ProviderKind, &e.Model, &e.PromptVersion,
			&body, &e.CostMicros, &job, &created); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(body), &e.Result)
		if job.Valid {
			e.JobID = &job.Int64
		}
		e.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
		out = append(out, e)
	}
	return out, rows.Err()
}

// Label is one thing a person said about a reading.
type Label struct {
	ID           int64     `json:"id"`
	ReceiptID    int64     `json:"receipt_id"`
	ExtractionID *int64    `json:"extraction_id"`
	ItemIndex    *int      `json:"item_index"`
	Kind         string    `json:"kind"`
	Field        string    `json:"field,omitempty"`
	Before       any       `json:"before,omitempty"`
	After        any       `json:"after,omitempty"`
	ByUser       string    `json:"by_user"`
	At           time.Time `json:"at"`
}

func jsonOrNil(v any) any {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// AddLabel records one label.
func (s Store) AddLabel(ctx context.Context, l Label) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO labels (receipt_id, extraction_id, item_index, kind, field, before,
		after, by_user, at) VALUES (?, ?, ?, ?, NULLIF(?, ''), ?, ?, NULLIF(?, ''), ?)`,
		l.ReceiptID, l.ExtractionID, l.ItemIndex, l.Kind, l.Field, jsonOrNil(l.Before), jsonOrNil(l.After),
		l.ByUser, time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

// Labels returns every label, or one receipt's (receiptID > 0).
func (s Store) Labels(ctx context.Context, receiptID int64) ([]Label, error) {
	q := `SELECT id, receipt_id, extraction_id, item_index, kind, COALESCE(field, ''), before, after,
		COALESCE(by_user, ''), at FROM labels`
	args := []any{}
	if receiptID > 0 {
		q += ` WHERE receipt_id = ?`
		args = append(args, receiptID)
	}
	rows, err := s.DB.QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Label{}
	for rows.Next() {
		var l Label
		var ext sql.NullInt64
		var idx sql.NullInt64
		var before, after sql.NullString
		var at string
		if err := rows.Scan(&l.ID, &l.ReceiptID, &ext, &idx, &l.Kind, &l.Field, &before, &after, &l.ByUser, &at); err != nil {
			return nil, err
		}
		if ext.Valid {
			l.ExtractionID = &ext.Int64
		}
		if idx.Valid {
			i := int(idx.Int64)
			l.ItemIndex = &i
		}
		if before.Valid {
			json.Unmarshal([]byte(before.String), &l.Before)
		}
		if after.Valid {
			json.Unmarshal([]byte(after.String), &l.After)
		}
		l.At, _ = time.Parse(time.RFC3339Nano, at)
		out = append(out, l)
	}
	return out, rows.Err()
}
