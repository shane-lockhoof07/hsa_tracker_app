// Package store reads and writes receipts.
package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hsa-app/internal/money"
)

const (
	StatusYes       = "Yes"
	StatusNo        = "No"
	StatusPartially = "Partially"
)

// ValidStatus reports whether s is one of the three statuses.
func ValidStatus(s string) bool {
	return s == StatusYes || s == StatusNo || s == StatusPartially
}

var ErrNotFound = errors.New("receipt not found")

// Receipt is one stored receipt. Total is the HSA-qualified portion: the
// whole receipt for Yes, only the qualified items for Partially.
type Receipt struct {
	ID         int64
	AccountID  int64
	UploadedBy *string
	// LegacyUser is the Postgres-era user_id ("household"); only the one-off
	// copy uses it, to fill the baseline schema.
	LegacyUser string
	Vendor    string
	Total     money.Cents
	Date      string // YYYY-MM-DD
	Status    string
	ImagePath string // relative to the receipt root
	ImageHash string
	RawText   string // stored for later use; not read back by Get and the lists
	Used      bool
	UsedDate  *time.Time
	UseReason *string
	CreatedAt time.Time
	DeletedAt *time.Time

	// Review state (migration 0004).
	NeedsReview  bool
	ReviewReason *string
	LockedAt     *time.Time // a person confirmed or edited it
	Suggestion   *string    // JSON: what the overnight pass would change
	ExtractionID *int64     // the reading the current values came from
	Confidence   *float64

	loadedPath string // ImagePath as read from the database; see Update
}

// Qualified is derived from the status, never stored separately.
func (r Receipt) Qualified() bool { return r.Status == StatusYes || r.Status == StatusPartially }

// Year is the receipt's year, for the file layout.
func (r Receipt) Year() int {
	t, err := time.Parse("2006-01-02", r.Date)
	if err != nil {
		return time.Now().UTC().Year()
	}
	return t.Year()
}

type Store struct{ DB *sql.DB }

// raw_text is left out: nothing shows it, and it is most of a receipt's bytes.
const cols = `id, account_id, uploaded_by, vendor, total_cents, date, hsa_status, image_path, image_hash,
	used, used_date, use_reason, created_at, deleted_at,
	needs_review, review_reason, locked_at, suggestion, extraction_id, confidence`

type scanner interface{ Scan(...any) error }

func scan(row scanner) (Receipt, error) {
	var r Receipt
	var used int
	var usedDate, deletedAt sql.NullString
	var useReason sql.NullString
	var created string
	var by sql.NullString
	var needs int
	var reason, locked, sugg sql.NullString
	var extID sql.NullInt64
	var conf sql.NullFloat64
	err := row.Scan(&r.ID, &r.AccountID, &by, &r.Vendor, &r.Total, &r.Date, &r.Status, &r.ImagePath,
		&r.ImageHash, &used, &usedDate, &useReason, &created, &deletedAt,
		&needs, &reason, &locked, &sugg, &extID, &conf)
	if err != nil {
		return r, err
	}
	r.Used = used == 1
	r.NeedsReview = needs == 1
	r.LockedAt = parseTime(locked)
	if reason.Valid {
		v := reason.String
		r.ReviewReason = &v
	}
	if sugg.Valid {
		v := sugg.String
		r.Suggestion = &v
	}
	if extID.Valid {
		r.ExtractionID = &extID.Int64
	}
	if conf.Valid {
		r.Confidence = &conf.Float64
	}
	if by.Valid {
		v := by.String
		r.UploadedBy = &v
	}
	r.UsedDate = parseTime(usedDate)
	r.DeletedAt = parseTime(deletedAt)
	if useReason.Valid {
		v := useReason.String
		r.UseReason = &v
	}
	if t := parseTime(sql.NullString{String: created, Valid: true}); t != nil {
		r.CreatedAt = *t
	}
	r.loadedPath = r.ImagePath
	return r, nil
}

func parseTime(s sql.NullString) *time.Time {
	if !s.Valid || s.String == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s.String)
	if err != nil {
		return nil
	}
	return &t
}

func fmtTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (s Store) list(ctx context.Context, where string, args ...any) ([]Receipt, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+cols+` FROM receipts WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Receipt{}
	for rows.Next() {
		r, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Live returns the account's receipts that aren't deleted, newest first.
func (s Store) Live(ctx context.Context, accountID int64) ([]Receipt, error) {
	return s.list(ctx, `account_id = ? AND deleted_at IS NULL ORDER BY date DESC, id DESC`, accountID)
}

// Eligible: live, unused and qualified, oldest first (so deduction uses old
// receipts before new ones).
func (s Store) Eligible(ctx context.Context, accountID int64) ([]Receipt, error) {
	return s.list(ctx, `account_id = ? AND deleted_at IS NULL AND used = 0
		AND hsa_status IN ('Yes', 'Partially') ORDER BY date ASC, id ASC`, accountID)
}

// Deleted returns the account's soft-deleted receipts.
func (s Store) Deleted(ctx context.Context, accountID int64) ([]Receipt, error) {
	return s.list(ctx, `account_id = ? AND deleted_at IS NOT NULL ORDER BY deleted_at DESC`, accountID)
}

// Get returns one receipt, deleted or not.
func (s Store) Get(ctx context.Context, id int64) (Receipt, error) {
	r, err := scan(s.DB.QueryRowContext(ctx, `SELECT `+cols+` FROM receipts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// ByHash finds a live receipt with this image hash. A deleted one doesn't
// count: re-uploading something you deleted is a deliberate re-add.
func (s Store) ByHash(ctx context.Context, accountID int64, hash string) (*Receipt, error) {
	rs, err := s.list(ctx, `account_id = ? AND image_hash = ? AND deleted_at IS NULL LIMIT 1`, accountID, hash)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

// Duplicate finds a live receipt with the same vendor, amount and date.
func (s Store) Duplicate(ctx context.Context, accountID int64, vendor string, total money.Cents, date string) (*Receipt, error) {
	rs, err := s.list(ctx, `account_id = ? AND vendor = ? AND total_cents = ? AND date = ?
		AND deleted_at IS NULL LIMIT 1`, accountID, vendor, total, date)
	if err != nil || len(rs) == 0 {
		return nil, err
	}
	return &rs[0], nil
}

// Create inserts r and sets its ID and CreatedAt.
func (s Store) Create(ctx context.Context, r *Receipt) error {
	r.CreatedAt = time.Now().UTC()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO receipts (account_id, uploaded_by, vendor, total_cents, date,
		hsa_status, image_path, image_hash, raw_text, used, used_date, use_reason, created_at, deleted_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.AccountID, r.UploadedBy, r.Vendor, r.Total, r.Date, r.Status, r.ImagePath, r.ImageHash, r.RawText,
		boolInt(r.Used), fmtTime(r.UsedDate), r.UseReason, fmtTime(&r.CreatedAt), fmtTime(r.DeletedAt))
	if err != nil {
		return err
	}
	r.ID, err = res.LastInsertId()
	return err
}

// Update saves what a person changed. LockedAt is saved in the same statement
// (the first one stays), so the overnight pass can't come in between. The path
// is only written if the caller moved the file: the pass may have moved it to
// another year since r was read.
func (s Store) Update(ctx context.Context, r Receipt) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE receipts SET vendor = ?, total_cents = ?, date = ?,
		hsa_status = ?, used = ?, used_date = ?, use_reason = ?,
		image_path = CASE WHEN ? THEN ? ELSE image_path END, deleted_at = ?,
		locked_at = COALESCE(locked_at, ?) WHERE id = ?`,
		r.Vendor, r.Total, r.Date, r.Status, boolInt(r.Used), fmtTime(r.UsedDate), r.UseReason,
		r.ImagePath != r.loadedPath, r.ImagePath, fmtTime(r.DeletedAt), fmtTime(r.LockedAt), r.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetReview flags a receipt for a person (or clears the flag).
func (s Store) SetReview(ctx context.Context, id int64, needs bool, reason *string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE receipts SET needs_review = ?, review_reason = ? WHERE id = ?`,
		boolInt(needs), reason, id)
	return err
}

// Lock records that a person confirmed or edited the receipt: from now on
// the overnight pass only suggests.
func (s Store) Lock(ctx context.Context, id int64, at time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE receipts SET locked_at = COALESCE(locked_at, ?) WHERE id = ?`,
		fmtTime(&at), id)
	return err
}

// SetSuggestion stores (or clears, with nil) the overnight pass's suggestion.
func (s Store) SetSuggestion(ctx context.Context, id int64, suggestion *string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE receipts SET suggestion = ? WHERE id = ?`, suggestion, id)
	return err
}

// SetExtraction points the receipt at the reading its values came from.
func (s Store) SetExtraction(ctx context.Context, id, extractionID int64, confidence *float64) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE receipts SET extraction_id = ?, confidence = ? WHERE id = ?`,
		extractionID, confidence, id)
	return err
}
