// Package refine is the overnight pass: re-read a receipt with the strong
// model and reconcile it with what the fast model read at upload.
//
//   - Agrees: the receipt now points at the newer reading; a "low
//     confidence" flag is cleared.
//   - Disagrees, receipt untouched by a person: the strong reading wins and
//     the receipt is flagged "refined" so someone checks it.
//   - Disagrees, receipt confirmed or edited by a person (locked): nothing
//     changes; the strong reading is attached as a *suggestion* the person
//     can accept or dismiss.
package refine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/files"
	"hsa-app/internal/jobs"
	"hsa-app/internal/money"
	"hsa-app/internal/ocr"
	"hsa-app/internal/store"
)

const Kind = "refine_receipt"

// LowConfidence: below this, a fast reading is flagged for a person.
const LowConfidence = 0.75

type Reader interface {
	Read(ctx context.Context, who ocr.Who, route, tier, filename string, data []byte) (*ocr.Reading, error)
}

type Refiner struct {
	Store  store.Store
	Files  files.Store
	Reader Reader
}

type Payload struct {
	ReceiptID int64 `json:"receipt_id"`
}

func strp(s string) *string { return &s }

// ToReading converts a worker result into the stored reading shape.
func ToReading(r ocr.Result, fallbackDate string) store.Reading {
	date := fallbackDate
	if t, err := time.Parse("01/02/2006", strings.TrimSpace(r.Date)); err == nil {
		date = t.Format("2006-01-02")
	}
	status := r.HSAStatus
	if !store.ValidStatus(status) {
		status = store.StatusNo
		if r.HSAQualified {
			status = store.StatusYes
		}
	}
	items := make([]store.LineItem, 0, len(r.LineItems))
	for _, i := range r.LineItems {
		items = append(items, store.LineItem{Description: i.Description, Amount: i.Amount, HSAQualified: i.HSAQualified, Reason: i.Reason})
	}
	total, _ := money.FromFloat(r.Amount)
	return store.Reading{Vendor: strings.TrimSpace(r.Vendor), Date: date, Total: total.Dollars(), Status: status,
		LineItems: items, Confidence: r.Confidence}
}

// Differs reports whether two readings disagree on anything stored on the
// receipt (vendor, date, amount, status).
func Differs(a, b store.Reading) bool {
	ac, _ := money.FromFloat(a.Total)
	bc, _ := money.FromFloat(b.Total)
	return !strings.EqualFold(strings.TrimSpace(a.Vendor), strings.TrimSpace(b.Vendor)) ||
		a.Date != b.Date || ac != bc || a.Status != b.Status
}

func current(r store.Receipt) store.Reading {
	return store.Reading{Vendor: r.Vendor, Date: r.Date, Total: r.Total.Dollars(), Status: r.Status}
}

// Handle is the job handler.
func (f *Refiner) Handle(ctx context.Context, j jobs.Job) error {
	var p Payload
	if err := json.Unmarshal(j.Payload, &p); err != nil || p.ReceiptID == 0 {
		return errors.New("bad payload")
	}
	rec, err := f.Store.Get(ctx, p.ReceiptID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && rec.DeletedAt != nil) {
		return nil // gone or deleted: nothing to refine
	}
	if err != nil {
		return err
	}
	abs, err := f.Files.Resolve(rec.ImagePath)
	if err != nil {
		return nil // no file to read
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return err
	}
	var jobRef *int64
	if j.ID > 0 {
		id := j.ID
		jobRef = &id
	}
	who := ocr.Who{UserID: j.UserID, AccountID: &rec.AccountID, ReceiptID: &rec.ID, JobID: jobRef}
	reading, err := f.Reader.Read(ctx, who, ai.ReadReceipt, ai.Strong, filepath.Base(abs), data)
	var we *ocr.WorkerError
	switch {
	case errors.Is(err, ai.ErrOverLimit):
		return &jobs.RetryLater{Reason: "monthly AI limit reached", Delay: 24 * time.Hour}
	case errors.Is(err, ai.ErrNotConfigured):
		return &jobs.RetryLater{Reason: "no AI provider configured", Delay: 6 * time.Hour}
	case errors.As(err, &we) && we.Refused():
		return nil // the strong model found nothing to read; keep the fast reading
	case errors.As(err, &we) && we.Busy():
		return &jobs.RetryLater{Reason: "local AI queue busy", Delay: 30 * time.Minute}
	case err != nil:
		return err
	}

	strong := ToReading(reading.Result, rec.Date)
	ext := store.Extraction{ReceiptID: rec.ID, Tier: ai.Strong, ProviderKind: reading.Kind, Model: reading.Model,
		PromptVersion: reading.PromptVersion, Result: strong, CostMicros: reading.CostMicros, JobID: jobRef}
	if err := f.Store.AddExtraction(ctx, &ext); err != nil {
		return err
	}

	if !Differs(current(rec), strong) {
		if err := f.Store.SetExtraction(ctx, rec.ID, ext.ID, strong.Confidence); err != nil {
			return err
		}
		if rec.ReviewReason != nil && *rec.ReviewReason == "low_confidence" {
			return f.Store.SetReview(ctx, rec.ID, false, nil)
		}
		return nil
	}

	if rec.LockedAt != nil {
		// A person has the last word: suggest, never overwrite.
		b, _ := json.Marshal(strong)
		if err := f.Store.SetSuggestion(ctx, rec.ID, strp(string(b))); err != nil {
			return err
		}
		return f.Store.SetReview(ctx, rec.ID, true, strp("suggestion"))
	}

	// Untouched by a person: the strong reading wins, flagged for a check.
	oldYear := rec.Year()
	total, _ := money.FromFloat(strong.Total)
	rec.Vendor, rec.Date, rec.Total, rec.Status = strong.Vendor, strong.Date, total, strong.Status
	oldPath := rec.ImagePath
	if rec.Year() != oldYear && !rec.Used && rec.ImagePath != "" {
		if moved, err := f.Files.Move(rec.ImagePath, files.Unused, rec.Year()); err == nil {
			rec.ImagePath = moved
		}
	}
	if err := f.Store.Update(ctx, rec); err != nil {
		if rec.ImagePath != oldPath {
			f.Files.Move(rec.ImagePath, files.Unused, oldYear)
		}
		return err
	}
	if err := f.Store.SetExtraction(ctx, rec.ID, ext.ID, strong.Confidence); err != nil {
		return err
	}
	return f.Store.SetReview(ctx, rec.ID, true, strp("refined"))
}
