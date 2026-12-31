// Package demo is the public demo (HSA_DEMO=true): made-up people and
// receipts, canned AI readings at no cost, and a nightly reset.
//
// It is the same app and the same code paths: the review story (a shaky
// first read corrected overnight, a person's edit that the overnight pass only
// suggests changes to) is produced by running the real refine pass over the
// canned readings, not by writing rows that pretend to be its output.
package demo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"strings"
	"time"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"hsa-app/internal/ai"
	"hsa-app/internal/auth"
	"hsa-app/internal/files"
	"hsa-app/internal/money"
	"hsa-app/internal/ocr"
	"hsa-app/internal/store"
	"hsa-app/internal/users"
)

// Account is a published demo sign-in.
type Account struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	About       string `json:"about"`
}

var Accounts = []Account{
	{"riley", "demo-riley-pass", "Riley (owner)", users.RoleMember, "Owns the family HSA: upload, review, reimburse"},
	{"sam", "demo-sam-pass", "Sam (viewer)", users.RoleMember, "Can see the family HSA but not change it"},
	{"admin", "demo-admin-pass", "Ada (admin)", users.RoleAdmin, "Administration: people, AI settings, overnight runs"},
}

// Sample is one synthetic receipt: what is printed on it, what the fast
// model "reads", and what the strong model "reads".
type Sample struct {
	Lines  []string
	Fast   ocr.Result
	Strong ocr.Result
}

func items(desc ...any) []ocr.LineItem {
	var out []ocr.LineItem
	for i := 0; i+2 < len(desc); i += 3 {
		out = append(out, ocr.LineItem{Description: desc[i].(string), Amount: desc[i+1].(float64),
			HSAQualified: desc[i+2].(bool), Reason: map[bool]string{true: "eligible under Pub. 502", false: "not medical"}[desc[i+2].(bool)]})
	}
	return out
}

func conf(v float64) *float64 { return &v }

func res(vendor, date string, amount float64, status string, c float64, it []ocr.LineItem) ocr.Result {
	return ocr.Result{Vendor: vendor, Date: date, Amount: amount, HSAStatus: status, HSAQualified: status != "No",
		LineItems: it, Confidence: conf(c), RawText: "synthetic demo receipt"}
}

var cvsItems = items("Amoxicillin 500mg (Rx)", 12.00, true, "Bandages 30ct", 6.49, true)
var walgreensItems = items("Ibuprofen 200mg", 9.99, true, "Allergy relief 24ct", 14.29, true, "Chocolate bar", 2.50, false)

// Samples, in upload order. Each tells part of the story.
var Samples = []Sample{
	{ // Read well the first time: nothing to review.
		Lines:  []string{"CVS Pharmacy", "10/03/2026", "Amoxicillin 500mg Rx  12.00", "Bandages 30ct         6.49", "TOTAL                18.49"},
		Fast:   res("CVS Pharmacy", "10/03/2026", 18.49, "Yes", 0.94, cvsItems),
		Strong: res("CVS Pharmacy", "10/03/2026", 18.49, "Yes", 0.97, cvsItems),
	},
	{ // Misread at upload, unsure; the overnight pass corrects it.
		Lines:  []string{"Walgreens", "10/11/2026", "Ibuprofen 200mg        9.99", "Allergy relief 24ct   14.29", "Chocolate bar          2.50", "TOTAL                26.78"},
		Fast:   res("Walgrns", "10/11/2026", 18.28, "Partially", 0.58, walgreensItems),
		Strong: res("Walgreens", "10/11/2026", 24.28, "Partially", 0.95, walgreensItems),
	},
	{ // A person fixed the amount; overnight the strong model disagrees:
		// it may only suggest.
		Lines:  []string{"Mountain Dental", "09/22/2026", "Cleaning & exam      95.00", "Fluoride             25.00", "TOTAL               120.00"},
		Fast:   res("Mountain Dental", "09/22/2026", 95.00, "Yes", 0.81, items("Cleaning & exam", 95.00, true)),
		Strong: res("Mountain Dental", "09/22/2026", 120.00, "Yes", 0.96, items("Cleaning & exam", 95.00, true, "Fluoride", 25.00, true)),
	},
	{ // Already used for a reimbursement.
		Lines:  []string{"Eye Care Center", "08/14/2026", "Contact lenses 6mo   64.00", "Solution 2x12oz      18.00", "TOTAL                82.00"},
		Fast:   res("Eye Care Center", "08/14/2026", 82.00, "Yes", 0.92, items("Contact lenses 6mo", 64.00, true, "Solution 2x12oz", 18.00, true)),
		Strong: res("Eye Care Center", "08/14/2026", 82.00, "Yes", 0.96, items("Contact lenses 6mo", 64.00, true, "Solution 2x12oz", 18.00, true)),
	},
	{ // Not eligible at all.
		Lines:  []string{"Target", "11/01/2026", "Shampoo              7.99", "Paper towels        12.49", "TOTAL               20.48"},
		Fast:   res("Target", "11/01/2026", 0, "No", 0.9, items("Shampoo", 7.99, false, "Paper towels", 12.49, false)),
		Strong: res("Target", "11/01/2026", 0, "No", 0.95, items("Shampoo", 7.99, false, "Paper towels", 12.49, false)),
	},
	{ // Uploaded today: still waiting for its night (an admin can run it).
		Lines:  []string{"City Urgent Care", "11/24/2026", "Visit copay          40.00", "TOTAL                40.00"},
		Fast:   res("City Urgnt Care", "11/24/2026", 40.00, "Yes", 0.66, items("Visit copay", 40.00, true)),
		Strong: res("City Urgent Care", "11/24/2026", 40.00, "Yes", 0.97, items("Visit copay", 40.00, true)),
	},
}

// Image draws a sample as a receipt-looking PNG.
func (s Sample) Image() []byte {
	w, h := 220, 40+len(s.Lines)*18
	small := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(small, small.Bounds(), &image.Uniform{color.RGBA{0xfb, 0xfa, 0xf5, 0xff}}, image.Point{}, draw.Src)
	d := font.Drawer{Dst: small, Src: image.NewUniform(color.RGBA{0x22, 0x22, 0x22, 0xff}), Face: basicfont.Face7x13}
	for i, line := range s.Lines {
		d.Dot = fixed.P(12, 28+i*18)
		d.DrawString(line)
	}
	d.Dot = fixed.P(12, h-8)
	d.DrawString("** demo receipt **")
	big := image.NewRGBA(image.Rect(0, 0, w*3, h*3))
	draw.NearestNeighbor.Scale(big, big.Bounds(), small, small.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	png.Encode(&buf, big)
	return buf.Bytes()
}

func hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Reader answers instead of a model: the sample's canned readings, or a
// generic one for anything else a visitor uploads. Every call is recorded
// at $0, so the usage pages show real activity.
type Reader struct {
	AI      *ai.Store
	byHash  map[string]Sample
	generic Sample
}

func NewReader(a *ai.Store) *Reader {
	r := &Reader{AI: a, byHash: map[string]Sample{}}
	for _, s := range Samples {
		r.byHash[hash(s.Image())] = s
	}
	gi := items("Pain reliever 50ct", 8.99, true, "First aid kit", 15.00, true, "Snacks", 4.25, false)
	r.generic = Sample{
		Fast:   res("Demo Pharmacy", time.Now().UTC().Format("01/02/2006"), 23.99, "Partially", 0.7, gi),
		Strong: res("Demo Pharmacy", time.Now().UTC().Format("01/02/2006"), 23.99, "Partially", 0.96, gi),
	}
	return r
}

func (r *Reader) Read(ctx context.Context, who ocr.Who, route, tier, filename string, data []byte) (*ocr.Reading, error) {
	s, ok := r.byHash[hash(data)]
	if !ok {
		s = r.generic
	}
	result := s.Fast
	model := "demo-fast-reader"
	if tier == ai.Strong {
		result, model = s.Strong, "demo-strong-reader"
	}
	reading := &ocr.Reading{Result: result, Model: model, PromptVersion: "demo", Tier: tier, Kind: "demo"}
	reading.Usage.InputTokens, reading.Usage.OutputTokens = 1500, 400
	r.AI.Record(ctx, ai.Call{UserID: who.UserID, AccountID: who.AccountID, ReceiptID: who.ReceiptID, JobID: who.JobID,
		Route: route, Tier: tier, Kind: "demo", Model: model, OK: true, InputTokens: 1500, OutputTokens: 400})
	return reading, nil
}

// --------------------------------------------------------------- reset --

// Tables wiped on reset, children first.
var wipe = []string{"labels", "extractions", "jobs", "ai_calls", "receipts", "account_members", "accounts",
	"sessions", "user_limits", "ai_routes", "ai_providers", "app_settings", "users"}

// Reset wipes everything (the audit log via its own triggers' bypass: it is
// recreated, not edited) and builds the demo world. upload stores a receipt
// the way the API does; refine runs the overnight pass for one receipt.
type World struct {
	DB     *sql.DB
	Files  files.Store
	Upload func(ctx context.Context, accountID int64, userID string, s Sample) (store.Receipt, error)
	Refine func(ctx context.Context, receiptID int64, userID string) error
}

func (w World) Reset(ctx context.Context) error {
	tx, err := w.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The audit log is append-only by trigger; in the demo it is rebuilt from
	// scratch, so drop the triggers, clear it, and put them back.
	var trig []struct{ name, sql string }
	rows, err := tx.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'trigger' AND tbl_name = 'audit_log'`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var n, s string
		rows.Scan(&n, &s)
		trig = append(trig, struct{ name, sql string }{n, s})
	}
	rows.Close()
	for _, t := range trig {
		tx.ExecContext(ctx, `DROP TRIGGER `+t.name)
	}
	tx.ExecContext(ctx, `DELETE FROM audit_log`)
	for _, t := range trig {
		if _, err := tx.ExecContext(ctx, t.sql); err != nil {
			return err
		}
	}
	for _, table := range wipe {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return fmt.Errorf("wipe %s: %w", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Files from the previous day's visitors.
	for _, b := range []string{files.Unused, files.Used, files.Deleted} {
		if abs, err := w.Files.Resolve(b + "/x"); err == nil {
			os.RemoveAll(strings.TrimSuffix(abs, "x"))
		}
	}
	w.Files.Ensure()

	us := users.Store{DB: w.DB}
	ids := map[string]string{}
	for _, a := range Accounts {
		h, err := auth.Hash(ctx, a.Password)
		if err != nil {
			return err
		}
		u, err := us.Create(ctx, a.Username, a.DisplayName, h, a.Role)
		if err != nil {
			return err
		}
		ids[a.Username] = u.ID
	}
	acct, err := us.CreateAccount(ctx, "Family HSA", ids["riley"])
	if err != nil {
		return err
	}
	us.SetMember(ctx, acct.ID, ids["sam"], users.Viewer)
	st := store.Store{DB: w.DB}

	var recs []store.Receipt
	for _, s := range Samples {
		rec, err := w.Upload(ctx, acct.ID, ids["riley"], s)
		if err != nil {
			return fmt.Errorf("demo upload: %w", err)
		}
		recs = append(recs, rec)
	}
	now := time.Now().UTC()
	// 3: Riley corrected the amount by hand before the overnight pass.
	dental := recs[2]
	dental.Total, _ = money.FromFloat(95)
	dental.Vendor = "Mountain Dental Group"
	st.Update(ctx, dental)
	st.Lock(ctx, dental.ID, now)
	// 4: used for a reimbursement in October.
	eye := recs[3]
	used := time.Date(2026, 10, 2, 15, 0, 0, 0, time.UTC)
	reason := "October transfer"
	if moved, err := w.Files.Move(eye.ImagePath, files.Used, 2026); err == nil {
		eye.ImagePath = moved
	}
	eye.Used, eye.UsedDate, eye.UseReason = true, &used, &reason
	st.Update(ctx, eye)
	st.Lock(ctx, eye.ID, now)
	// The overnight pass has run for all but the newest upload.
	for _, r := range recs[:len(recs)-1] {
		if err := w.Refine(ctx, r.ID, ids["riley"]); err != nil {
			return fmt.Errorf("demo refine: %w", err)
		}
	}
	_, err = w.DB.ExecContext(ctx, `UPDATE jobs SET status = 'done', finished_at = ? WHERE status = 'pending'
		AND payload NOT LIKE ?`, now.Format(time.RFC3339Nano), fmt.Sprintf(`%%"receipt_id":%d}%%`, recs[len(recs)-1].ID))
	return err
}
