// Package pgcopy is the one-off move of the receipts from Postgres to SQLite.
//
// Postgres is only read. The SQLite file is built at the baseline schema
// (migration 1), filled, and then every row is read back and compared field
// by field with what Postgres held. Later migrations run when the API starts,
// as on any older database. Receipt files are checked, never touched: missing
// files and orphans (files no row points at) are reported.
package pgcopy

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "github.com/lib/pq"

	"hsa-app/internal/db"
	"hsa-app/internal/money"
	"hsa-app/internal/store"
)

// OldRoot is where the Postgres-era app mounted the receipts; stored paths
// start with it.
const OldRoot = "/data/hsa/"

type Options struct {
	PGURL       string
	SQLitePath  string
	ReceiptsDir string // the receipt root as mounted for this run ("" = skip file checks)
	Force       bool   // overwrite an existing SQLite file (a previous trial run)
	Out         io.Writer
	Connect     func(string) (*sql.DB, error) // tests may swap this
	Attempts    int
	Delay       time.Duration
}

// Run copies and verifies. A nil error means every row and field matched.
func Run(ctx context.Context, o Options) error {
	if o.Out == nil {
		o.Out = os.Stdout
	}
	if o.Attempts == 0 {
		o.Attempts = 20
	}
	if o.Delay == 0 {
		o.Delay = 3 * time.Second
	}
	if _, err := os.Stat(o.SQLitePath); err == nil {
		if !o.Force {
			return fmt.Errorf("%s already exists; pass --force to replace a previous trial run", o.SQLitePath)
		}
		for _, sfx := range []string{"", "-wal", "-shm"} {
			os.Remove(o.SQLitePath + sfx)
		}
	}

	src, err := connectWithRetry(ctx, o)
	if err != nil {
		return err
	}
	defer src.Close()
	rows, err := readPostgres(ctx, src)
	if err != nil {
		return err
	}
	fmt.Fprintf(o.Out, "Read %d receipts from Postgres.\n", len(rows))

	conv := make([]store.Receipt, 0, len(rows))
	for _, r := range rows {
		c, notes, err := convert(r)
		if err != nil {
			return fmt.Errorf("receipt %d: %w", r.ID, err)
		}
		for _, n := range notes {
			fmt.Fprintf(o.Out, "  note: receipt %d: %s\n", r.ID, n)
		}
		conv = append(conv, c)
	}

	if err := os.MkdirAll(filepath.Dir(o.SQLitePath), 0o750); err != nil {
		return err
	}
	dst, err := db.Open(o.SQLitePath)
	if err != nil {
		return err
	}
	defer dst.Close()
	if _, err := db.MigrateTo(ctx, dst, 1); err != nil {
		return err
	}
	if err := insert(ctx, dst, conv); err != nil {
		return err
	}
	fmt.Fprintf(o.Out, "receipts: %d rows copied\n", len(conv))

	problems, err := verify(ctx, dst, conv)
	if err != nil {
		return err
	}
	if o.ReceiptsDir != "" {
		fileNotes, err := checkFiles(o.ReceiptsDir, conv)
		if err != nil {
			return err
		}
		for _, n := range fileNotes {
			fmt.Fprintln(o.Out, "  files:", n)
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(o.Out, "  MISMATCH:", p)
		}
		return fmt.Errorf("%d mismatches; the SQLite file must not be used", len(problems))
	}
	fmt.Fprintln(o.Out, "\nVerified: every row and every field matches Postgres.")
	return nil
}

func connectWithRetry(ctx context.Context, o Options) (*sql.DB, error) {
	open := o.Connect
	if open == nil {
		open = func(url string) (*sql.DB, error) { return sql.Open("postgres", url) }
	}
	var last error
	for i := 1; i <= o.Attempts; i++ {
		conn, err := open(o.PGURL)
		if err == nil {
			// A new pod can be refused, or unable to resolve DNS, for a few
			// seconds until the NetworkPolicy controller admits it.
			if err = conn.PingContext(ctx); err == nil {
				return conn, nil
			}
			conn.Close()
		}
		last = err
		if i < o.Attempts {
			fmt.Fprintf(o.Out, "Postgres not reachable yet (%v); retry %d/%d\n", err, i, o.Attempts-1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(o.Delay):
			}
		}
	}
	return nil, fmt.Errorf("could not reach Postgres: %w", last)
}

// pgRow is a receipt exactly as Postgres holds it (everything as text).
type pgRow struct {
	ID                                                   int64
	UserID, Vendor, Total, Date, Status, Qualified       sql.NullString
	ImagePath, ImageHash, RawText, Used                  sql.NullString
	UsedDate, UseReason, CreatedAt, DeletedAt            sql.NullString
}

func readPostgres(ctx context.Context, conn *sql.DB) ([]pgRow, error) {
	q := `SELECT id, user_id, vendor, total_amount::text, date::text, hsa_status,
		hsa_qualified::text, image_path, image_hash, raw_text, used::text,
		used_date::text, use_reason, created_at::text, deleted_at::text
		FROM receipts ORDER BY id`
	rs, err := conn.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("reading Postgres (is the schema at migration 004?): %w", err)
	}
	defer rs.Close()
	var out []pgRow
	for rs.Next() {
		var r pgRow
		if err := rs.Scan(&r.ID, &r.UserID, &r.Vendor, &r.Total, &r.Date, &r.Status, &r.Qualified,
			&r.ImagePath, &r.ImageHash, &r.RawText, &r.Used, &r.UsedDate, &r.UseReason,
			&r.CreatedAt, &r.DeletedAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

// pgTime parses a Postgres "timestamp without time zone". The old app wrote
// them from Go in a UTC container, so they are UTC.
func pgTime(s sql.NullString) (*time.Time, error) {
	if !s.Valid || s.String == "" {
		return nil, nil
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05.999999999", s.String, time.UTC)
	if err != nil {
		return nil, fmt.Errorf("bad timestamp %q", s.String)
	}
	return &t, nil
}

func convert(r pgRow) (store.Receipt, []string, error) {
	var notes []string
	out := store.Receipt{ID: r.ID, LegacyUser: r.UserID.String, Vendor: r.Vendor.String,
		ImageHash: r.ImageHash.String, RawText: r.RawText.String, Used: r.Used.String == "true"}
	if out.LegacyUser == "" {
		return out, nil, errors.New("no user_id")
	}
	total, err := money.Parse(r.Total.String)
	if err != nil {
		return out, nil, err
	}
	out.Total = total
	created, err := pgTime(r.CreatedAt)
	if err != nil {
		return out, nil, err
	}
	if created == nil {
		return out, nil, errors.New("no created_at")
	}
	out.CreatedAt = *created
	out.Date = r.Date.String
	if out.Date == "" {
		out.Date = created.Format("2006-01-02")
		notes = append(notes, "no date; using the upload date "+out.Date)
	}
	out.Status = r.Status.String
	if !store.ValidStatus(out.Status) {
		out.Status = store.StatusNo
		if r.Qualified.String == "true" {
			out.Status = store.StatusYes
		}
		notes = append(notes, fmt.Sprintf("status %q replaced by %q (from hsa_qualified)", r.Status.String, out.Status))
	}
	if r.ImagePath.String != "" {
		if !strings.HasPrefix(r.ImagePath.String, OldRoot) {
			return out, nil, fmt.Errorf("image_path %q is not under %s", r.ImagePath.String, OldRoot)
		}
		out.ImagePath = strings.TrimPrefix(r.ImagePath.String, OldRoot)
	}
	if out.UsedDate, err = pgTime(r.UsedDate); err != nil {
		return out, nil, err
	}
	if out.DeletedAt, err = pgTime(r.DeletedAt); err != nil {
		return out, nil, err
	}
	if r.UseReason.Valid {
		v := r.UseReason.String
		out.UseReason = &v
	}
	return out, notes, nil
}

func insert(ctx context.Context, conn *sql.DB, rs []store.Receipt) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, r := range rs {
		_, err := tx.ExecContext(ctx, `INSERT INTO receipts (id, user_id, vendor, total_cents, date,
			hsa_status, image_path, image_hash, raw_text, used, used_date, use_reason, created_at, deleted_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.ID, r.LegacyUser, r.Vendor, r.Total, r.Date, r.Status, r.ImagePath, r.ImageHash, r.RawText,
			b2i(r.Used), ts(r.UsedDate), r.UseReason, ts(&r.CreatedAt), ts(r.DeletedAt))
		if err != nil {
			return fmt.Errorf("insert receipt %d: %w", r.ID, err)
		}
	}
	return tx.Commit()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ts(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// getBaseline reads one row of the baseline (migration 1) table. Not the
// app's store: that follows the newest schema, which this file is not at.
func getBaseline(ctx context.Context, conn *sql.DB, id int64) (store.Receipt, error) {
	var r store.Receipt
	var used int
	var usedDate, useReason, deleted sql.NullString
	var created string
	err := conn.QueryRowContext(ctx, `SELECT user_id, vendor, total_cents, date, hsa_status, image_path,
		image_hash, raw_text, used, used_date, use_reason, created_at, deleted_at FROM receipts WHERE id = ?`, id).Scan(
		&r.LegacyUser, &r.Vendor, &r.Total, &r.Date, &r.Status, &r.ImagePath, &r.ImageHash, &r.RawText,
		&used, &usedDate, &useReason, &created, &deleted)
	if err != nil {
		return r, err
	}
	r.ID, r.Used = id, used == 1
	parse := func(s sql.NullString) *time.Time {
		if !s.Valid {
			return nil
		}
		t, err := time.Parse(time.RFC3339Nano, s.String)
		if err != nil {
			return nil
		}
		return &t
	}
	r.UsedDate, r.DeletedAt = parse(usedDate), parse(deleted)
	if c := parse(sql.NullString{String: created, Valid: true}); c != nil {
		r.CreatedAt = *c
	}
	if useReason.Valid {
		v := useReason.String
		r.UseReason = &v
	}
	return r, nil
}

// verify reads every row back and compares it with what Postgres held.
func verify(ctx context.Context, conn *sql.DB, want []store.Receipt) ([]string, error) {
	var problems []string
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM receipts`).Scan(&n); err != nil {
		return nil, err
	}
	if n != len(want) {
		problems = append(problems, fmt.Sprintf("%d rows in Postgres, %d in SQLite", len(want), n))
	}
	for _, w := range want {
		got, err := getBaseline(ctx, conn, w.ID)
		if err != nil {
			problems = append(problems, fmt.Sprintf("receipt %d: %v", w.ID, err))
			continue
		}
		cmp := func(field string, a, b any) {
			if fmt.Sprint(a) != fmt.Sprint(b) {
				problems = append(problems, fmt.Sprintf("receipt %d.%s: %v != %v", w.ID, field, a, b))
			}
		}
		cmp("user_id", w.LegacyUser, got.LegacyUser)
		cmp("vendor", w.Vendor, got.Vendor)
		cmp("total", w.Total, got.Total)
		cmp("date", w.Date, got.Date)
		cmp("status", w.Status, got.Status)
		cmp("image_path", w.ImagePath, got.ImagePath)
		cmp("image_hash", w.ImageHash, got.ImageHash)
		cmp("raw_text", w.RawText, got.RawText)
		cmp("used", w.Used, got.Used)
		cmp("used_date", tstr(w.UsedDate), tstr(got.UsedDate))
		cmp("use_reason", sstr(w.UseReason), sstr(got.UseReason))
		cmp("created_at", tstr(&w.CreatedAt), tstr(&got.CreatedAt))
		cmp("deleted_at", tstr(w.DeletedAt), tstr(got.DeletedAt))
	}
	return problems, nil
}

func tstr(t *time.Time) string {
	if t == nil {
		return "<nil>"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func sstr(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

// checkFiles reports referenced files that are missing and files no receipt
// points at. It never changes anything.
func checkFiles(root string, rs []store.Receipt) ([]string, error) {
	referenced := map[string]bool{}
	var notes []string
	for _, r := range rs {
		if r.ImagePath == "" {
			notes = append(notes, fmt.Sprintf("receipt %d has no file", r.ID))
			continue
		}
		referenced[r.ImagePath] = true
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(r.ImagePath))); err != nil {
			notes = append(notes, fmt.Sprintf("MISSING file for receipt %d: %s", r.ID, r.ImagePath))
		}
	}
	var orphans []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") || strings.HasPrefix(d.Name(), "_") {
				if rel != "." {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !referenced[rel] && !strings.HasPrefix(d.Name(), ".") {
			orphans = append(orphans, rel)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(orphans)
	for _, o := range orphans {
		notes = append(notes, "orphan (no receipt points at it, left in place): "+o)
	}
	notes = append(notes, fmt.Sprintf("%d referenced, %d orphans", len(referenced), len(orphans)))
	return notes, nil
}
