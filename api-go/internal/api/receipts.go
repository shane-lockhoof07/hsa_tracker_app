package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/deduct"
	"hsa-app/internal/files"
	"hsa-app/internal/money"
	"hsa-app/internal/ocr"
	"hsa-app/internal/store"
)

// MaxUpload bounds an uploaded receipt.
const MaxUpload = 20 << 20

var allowedExt = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".pdf": "application/pdf", ".heic": "image/heic", ".webp": "image/webp",
}

// receiptJSON is what the browser sees. No raw OCR text, no file path, no
// hash: those are internal (F9).
type receiptJSON struct {
	ID           int64      `json:"id"`
	AccountID    int64      `json:"account_id"`
	Vendor       string     `json:"vendor"`
	TotalAmount  float64    `json:"total_amount"`
	Date         string     `json:"date"`
	HSAQualified bool       `json:"hsa_qualified"`
	HSAStatus    string     `json:"hsa_status"`
	HasImage     bool       `json:"has_image"`
	Used         bool       `json:"used"`
	UsedDate     *time.Time `json:"used_date"`
	UseReason    *string    `json:"use_reason"`
	CreatedAt    time.Time  `json:"created_at"`
	DeletedAt    *time.Time `json:"deleted_at"`
	NeedsReview  bool            `json:"needs_review"`
	ReviewReason *string         `json:"review_reason"`
	Locked       bool            `json:"locked"`
	Suggestion   json.RawMessage `json:"suggestion"`
	Confidence   *float64        `json:"confidence"`
	// The reading the current values came from; item verdicts apply to it.
	ExtractionID *int64 `json:"extraction_id"`
}

func toJSON(r store.Receipt) receiptJSON {
	out := receiptJSON{ID: r.ID, AccountID: r.AccountID, Vendor: r.Vendor, TotalAmount: r.Total.Dollars(),
		Date: r.Date, HSAQualified: r.Qualified(), HSAStatus: r.Status, HasImage: r.ImagePath != "",
		Used: r.Used, UsedDate: r.UsedDate, UseReason: r.UseReason, CreatedAt: r.CreatedAt, DeletedAt: r.DeletedAt,
		NeedsReview: r.NeedsReview, ReviewReason: r.ReviewReason, Locked: r.LockedAt != nil, Confidence: r.Confidence,
		ExtractionID: r.ExtractionID,
		Suggestion: json.RawMessage("null")}
	if r.Suggestion != nil {
		out.Suggestion = json.RawMessage(*r.Suggestion)
	}
	return out
}

func listJSON(rs []store.Receipt) []receiptJSON {
	out := make([]receiptJSON, len(rs))
	for i, r := range rs {
		out[i] = toJSON(r)
	}
	return out
}

func (s *Server) listReceipts(w http.ResponseWriter, r *http.Request, rq *req) {
	rs, err := s.Store.Live(r.Context(), rq.Account)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, listJSON(rs))
}

func (s *Server) listDeleted(w http.ResponseWriter, r *http.Request, rq *req) {
	rs, err := s.Store.Deleted(r.Context(), rq.Account)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, listJSON(rs))
}

func (s *Server) getReceipt(w http.ResponseWriter, r *http.Request, rq *req) {
	writeJSON(w, http.StatusOK, toJSON(*rq.Receipt))
}

// upload: every check happens before anything is written, and a failed insert
// removes the file again, so no upload can leave an orphan behind.
func (s *Server) upload(w http.ResponseWriter, r *http.Request, rq *req) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxUpload+1<<20)
	filename, data, err := uploadedFile(r)
	if errors.Is(err, http.ErrMissingFile) {
		s.fail(w, http.StatusBadRequest, "No file in the request", nil)
		return
	} else if err != nil {
		s.fail(w, http.StatusRequestEntityTooLarge, "The file is too large (20 MB at most)", nil)
		return
	}
	if len(data) == 0 || len(data) > MaxUpload {
		s.fail(w, http.StatusBadRequest, "The file is empty or too large", nil)
		return
	}
	rec, err := s.AddReceipt(r.Context(), rq.Account, rq.User.ID, filename, data)
	var dup *DuplicateError
	var unusable *UnusableError
	var reading *ReadingError
	switch {
	case err == nil:
		writeJSON(w, http.StatusCreated, toJSON(rec))
	case errors.Is(err, ErrNotAReceiptFile):
		s.fail(w, http.StatusUnsupportedMediaType, "Upload a JPEG, PNG, WebP, HEIC or PDF", nil)
	case errors.As(err, &dup):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "duplicate", "message": dup.Message, "receipt": toJSON(dup.Existing)})
	case errors.As(err, &unusable):
		s.fail(w, http.StatusUnprocessableEntity, "The receipt reading was unusable: "+unusable.Err.Error(), nil)
	case errors.As(err, &reading):
		s.readingFailed(w, reading.Err)
	default:
		s.fail(w, 500, "", err)
	}
}

// uploadedFile reads the form's "file" straight into one buffer of the right
// size. ParseMultipartForm would write it to disk or memory first, and reading
// it from there into a growing buffer took three times its size.
func uploadedFile(r *http.Request) (name string, data []byte, err error) {
	form, err := r.MultipartReader()
	if err != nil {
		return "", nil, err
	}
	for {
		part, err := form.NextPart()
		if err == io.EOF {
			return "", nil, http.ErrMissingFile
		} else if err != nil {
			return "", nil, err
		}
		if part.FormName() != "file" || part.FileName() == "" {
			continue
		}
		size := r.ContentLength // a little more than the file
		if size < 0 || size > MaxUpload {
			size = MaxUpload
		}
		// ReadFrom wants some room left to see the end without growing.
		buf := bytes.NewBuffer(make([]byte, 0, size+1+bytes.MinRead))
		if _, err = buf.ReadFrom(io.LimitReader(part, MaxUpload+1)); err == nil {
			// Past the limit: the rest is only read to see if it ends.
			_, err = io.Copy(io.Discard, part)
		}
		return part.FileName(), buf.Bytes(), err
	}
}

var ErrNotAReceiptFile = errors.New("not a JPEG, PNG, WebP, HEIC or PDF")

// DuplicateError: this receipt (or one just like it) is already there.
type DuplicateError struct {
	Existing store.Receipt
	Message  string
}

func (e *DuplicateError) Error() string { return e.Message }

// ReadingError: reading the receipt failed (not configured, over the limit,
// the model declined, the worker was down).
type ReadingError struct{ Err error }

func (e *ReadingError) Error() string { return e.Err.Error() }
func (e *ReadingError) Unwrap() error { return e.Err }

// UnusableError: the model's reading can't be stored (e.g. a negative amount).
type UnusableError struct{ Err error }

func (e *UnusableError) Error() string { return e.Err.Error() }

// AddReceipt reads and stores one receipt file in an account. Every check
// happens before anything is written, and a failed insert removes the file
// again, so no upload can leave an orphan behind. Used by the upload route
// and the demo.
func (s *Server) AddReceipt(ctx context.Context, accountID int64, userID, filename string, data []byte) (store.Receipt, error) {
	// The type comes from the bytes, never the name; the stored extension
	// follows it, so the file server's content type is always the real one.
	ext, _, ok := files.Sniff(data)
	if !ok {
		return store.Receipt{}, ErrNotAReceiptFile
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	if dup, err := s.Store.ByHash(ctx, accountID, hash); err != nil {
		return store.Receipt{}, err
	} else if dup != nil {
		return store.Receipt{}, &DuplicateError{*dup, "This receipt has already been uploaded"}
	}
	tier := ai.Fast
	if policy, err := s.AI.Policy(ctx, ai.ReadReceipt); err == nil && policy == ai.StrongOnly {
		tier = ai.Strong
	}
	acct := accountID
	reading, err := s.Reader.Read(ctx, ocr.Who{UserID: userID, AccountID: &acct, Interactive: true}, ai.ReadReceipt, tier, filename, data)
	if err != nil {
		return store.Receipt{}, &ReadingError{err}
	}
	rec, err := s.fromReading(&reading.Result)
	if err != nil {
		return store.Receipt{}, &UnusableError{err}
	}
	rec.AccountID, rec.ImageHash = accountID, hash
	uid := userID
	rec.UploadedBy = &uid
	if dup, err := s.Store.Duplicate(ctx, accountID, rec.Vendor, rec.Total, rec.Date); err != nil {
		return store.Receipt{}, err
	} else if dup != nil {
		return store.Receipt{}, &DuplicateError{*dup, "A similar receipt already exists (same vendor, amount, and date)"}
	}
	rec.ImagePath = files.Rel(files.Unused, rec.Year(), files.SafeName(filename, ext))
	if err := s.Files.Write(rec.ImagePath, data); err != nil {
		return store.Receipt{}, err
	}
	if err := s.Store.Create(ctx, &rec); err != nil {
		if rmErr := s.Files.Remove(rec.ImagePath); rmErr != nil {
			s.Log.Error("could not remove file after a failed insert", "path", rec.ImagePath, "err", rmErr)
		}
		return store.Receipt{}, err
	}
	s.afterUpload(ctx, userID, &rec, reading)
	s.Log.Info("receipt uploaded", "id", rec.ID, "account", rec.AccountID, "status", rec.Status)
	return rec, nil
}

// readingFailed turns a reading error into an answer the person can act on.
func (s *Server) readingFailed(w http.ResponseWriter, err error) {
	var we *ocr.WorkerError
	switch {
	case errors.Is(err, ai.ErrNotConfigured):
		s.fail(w, http.StatusServiceUnavailable, ai.ErrNotConfigured.Error(), nil)
	case errors.Is(err, ai.ErrOverLimit):
		s.fail(w, http.StatusTooManyRequests, "Your AI limit for this month is used up. An admin can raise it.", nil)
	case errors.As(err, &we) && we.Class == "bad_upload":
		s.fail(w, http.StatusBadRequest, "That file isn't a readable image or PDF", nil)
	case errors.As(err, &we) && we.Refused():
		s.fail(w, http.StatusUnprocessableEntity, "The model couldn't read a receipt in that file", nil)
	case errors.As(err, &we) && we.Busy():
		s.fail(w, http.StatusServiceUnavailable, "The local AI is busy or still waking up. Try again in a few minutes.", nil)
	default:
		s.Log.Warn("receipt reading failed", "err", err)
		s.fail(w, http.StatusBadGateway, "Could not read the receipt. Try again, or check the AI settings.", nil)
	}
}

func (s *Server) fromReading(res *ocr.Result) (store.Receipt, error) {
	total, err := money.FromFloat(res.Amount)
	if err != nil {
		return store.Receipt{}, err
	}
	date := s.now().UTC().Format("2006-01-02")
	if t, err := time.Parse("01/02/2006", strings.TrimSpace(res.Date)); err == nil {
		date = t.Format("2006-01-02")
	}
	status := res.HSAStatus
	if !store.ValidStatus(status) {
		status = store.StatusNo
		if res.HSAQualified {
			status = store.StatusYes
		}
	}
	vendor := strings.TrimSpace(res.Vendor)
	if len(vendor) > 200 {
		vendor = vendor[:200]
	}
	return store.Receipt{Vendor: vendor, Total: total, Date: date, Status: status, RawText: res.RawText}, nil
}

func (s *Server) update(w http.ResponseWriter, r *http.Request, rq *req) {
	rec := *rq.Receipt
	before := rec
	var in struct {
		Vendor       *string  `json:"vendor"`
		TotalAmount  *float64 `json:"total_amount"`
		Date         *string  `json:"date"`
		HSAQualified *bool    `json:"hsa_qualified"`
		HSAStatus    *string  `json:"hsa_status"`
		Used         *bool    `json:"used"`
		UseReason    *string  `json:"use_reason"`
	}
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request body", nil)
		return
	}
	wasUsed := rec.Used
	if in.Vendor != nil {
		v := strings.TrimSpace(*in.Vendor)
		if len(v) > 200 {
			s.fail(w, http.StatusBadRequest, "Vendor is too long", nil)
			return
		}
		rec.Vendor = v
	}
	if in.TotalAmount != nil {
		c, err := money.FromFloat(*in.TotalAmount)
		if err != nil {
			s.fail(w, http.StatusBadRequest, err.Error(), nil)
			return
		}
		rec.Total = c
	}
	if in.Date != nil {
		d := strings.TrimSpace(*in.Date)
		if len(d) > 10 {
			d = d[:10]
		}
		if _, err := time.Parse("2006-01-02", d); err != nil {
			s.fail(w, http.StatusBadRequest, "Date must be YYYY-MM-DD", nil)
			return
		}
		rec.Date = d
	}
	if in.HSAQualified != nil && in.HSAStatus == nil {
		rec.Status = store.StatusNo
		if *in.HSAQualified {
			rec.Status = store.StatusYes
		}
	}
	if in.HSAStatus != nil {
		if !store.ValidStatus(*in.HSAStatus) {
			s.fail(w, http.StatusBadRequest, "Status must be Yes, No or Partially", nil)
			return
		}
		rec.Status = *in.HSAStatus
	}
	if in.Used != nil {
		rec.Used = *in.Used
		if rec.Used && !wasUsed {
			now := s.now().UTC()
			rec.UsedDate = &now
		} else if !rec.Used {
			rec.UsedDate = nil
		}
	}
	if in.UseReason != nil {
		v := strings.TrimSpace(*in.UseReason)
		if len(v) > 500 {
			s.fail(w, http.StatusBadRequest, "Reason is too long", nil)
			return
		}
		rec.UseReason = &v
	}

	oldPath := rec.ImagePath
	if wasUsed != rec.Used && rec.ImagePath != "" && rec.DeletedAt == nil {
		year := rec.Year()
		if rec.Used {
			year = rec.UsedDate.Year()
		}
		moved, err := s.Files.Move(rec.ImagePath, files.BucketFor(rec.Used, false), year)
		if err != nil {
			s.fail(w, 500, "", err)
			return
		}
		rec.ImagePath = moved
	}
	if err := s.Store.Update(r.Context(), rec); err != nil {
		s.undoMove(rec.ImagePath, oldPath)
		s.fail(w, 500, "", err)
		return
	}
	// A person acted on it: from now on the overnight pass only suggests.
	s.labelEdits(r, rq, before, rec)
	now := s.now().UTC()
	s.Store.Lock(r.Context(), rec.ID, now)
	rec.LockedAt = &now
	writeJSON(w, http.StatusOK, toJSON(rec))
}

// undoMove puts a file back where the database still says it is.
func (s *Server) undoMove(now, want string) {
	if now == want || want == "" {
		return
	}
	parts := strings.SplitN(want, "/", 3)
	if len(parts) != 3 {
		return
	}
	year, _ := strconv.Atoi(parts[1])
	if _, err := s.Files.Move(now, parts[0], year); err != nil {
		s.Log.Error("could not move a file back after a failed update", "from", now, "to", want, "err", err)
	}
}

// remove is a soft delete: the file moves to deleted/<year>/ first, and back
// again if the database update fails, so the two never disagree.
func (s *Server) remove(w http.ResponseWriter, r *http.Request, rq *req) {
	rec := *rq.Receipt
	if rec.DeletedAt == nil {
		oldPath := rec.ImagePath
		if rec.ImagePath != "" {
			moved, err := s.Files.Move(rec.ImagePath, files.Deleted, rec.Year())
			if err != nil {
				s.fail(w, 500, "", err)
				return
			}
			rec.ImagePath = moved
		}
		now := s.now().UTC()
		rec.DeletedAt = &now
		if err := s.Store.Update(r.Context(), rec); err != nil {
			s.undoMove(rec.ImagePath, oldPath)
			s.fail(w, 500, "", err)
			return
		}
		s.audit(r.Context(), rq, "receipt.deleted", "receipt", strconv.FormatInt(rec.ID, 10), nil)
	}
	writeJSON(w, http.StatusOK, toJSON(rec))
}

// restore undoes a delete, moving the file back to its bucket.
func (s *Server) restore(w http.ResponseWriter, r *http.Request, rq *req) {
	rec := *rq.Receipt
	if rec.DeletedAt != nil {
		oldPath := rec.ImagePath
		if rec.ImagePath != "" {
			year := rec.Year()
			if rec.Used && rec.UsedDate != nil {
				year = rec.UsedDate.Year()
			}
			moved, err := s.Files.Move(rec.ImagePath, files.BucketFor(rec.Used, false), year)
			if err != nil {
				s.fail(w, 500, "", err)
				return
			}
			rec.ImagePath = moved
		}
		rec.DeletedAt = nil
		if err := s.Store.Update(r.Context(), rec); err != nil {
			s.undoMove(rec.ImagePath, oldPath)
			s.fail(w, 500, "", err)
			return
		}
		s.audit(r.Context(), rq, "receipt.restored", "receipt", strconv.FormatInt(rec.ID, 10), nil)
	}
	writeJSON(w, http.StatusOK, toJSON(rec))
}

func (s *Server) deduct(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct {
		Amount float64 `json:"amount"`
	}
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	target, err := money.FromFloat(in.Amount)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err.Error(), nil)
		return
	}
	rs, err := s.Store.Eligible(r.Context(), rq.Account)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	amounts := make([]int64, len(rs))
	for i, rec := range rs {
		amounts[i] = int64(rec.Total)
	}
	chosen := []store.Receipt{}
	for _, i := range deduct.Choose(amounts, int64(target)) {
		chosen = append(chosen, rs[i])
	}
	writeJSON(w, http.StatusOK, listJSON(chosen))
}

// previewOver: a photo up to this size is shown as it is.
const previewOver = 300 << 10

// preview is the receipt's photo, small enough to show in the page: a phone's
// photo is several MB, and the page shows it about 500 pixels wide. If no
// preview can be made, it is the original.
func (s *Server) preview(w http.ResponseWriter, r *http.Request, rq *req) {
	abs, err := s.Files.Resolve(rq.Receipt.ImagePath)
	if err != nil {
		notFound(w, "File")
		return
	}
	if strings.EqualFold(filepath.Ext(abs), ".pdf") {
		// The page offers to open it instead, without downloading it first.
		s.fail(w, http.StatusUnsupportedMediaType, "A PDF has no preview", nil)
		return
	}
	small, err := s.smallPhoto(r.Context(), abs)
	if err != nil {
		s.Log.Warn("no preview, sending the original", "receipt", rq.Receipt.ID, "err", err)
	}
	if small == nil {
		s.file(w, r, rq)
		return
	}
	fileHeaders(w, "image/jpeg")
	w.Header().Set("Content-Length", strconv.Itoa(len(small)))
	w.Write(small)
}

// smallPhoto is nil when the photo itself is small, or gone.
func (s *Server) smallPhoto(ctx context.Context, abs string) ([]byte, error) {
	f, err := os.Open(abs)
	if err != nil {
		return nil, nil // file says so
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || s.Previews == nil || info.Size() <= previewOver {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return s.Previews.Preview(ctx, f, info.Size())
}

// fileHeaders: a receipt is never cached, and never rendered as a page of
// this origin, so a hostile PDF or SVG can't run script with the user's session.
func fileHeaders(w http.ResponseWriter, ctype string) {
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Security-Policy", "sandbox")
}

func (s *Server) file(w http.ResponseWriter, r *http.Request, rq *req) {
	abs, err := s.Files.Resolve(rq.Receipt.ImagePath)
	if err != nil {
		notFound(w, "File")
		return
	}
	ctype, ok := allowedExt[strings.ToLower(filepath.Ext(abs))]
	if !ok {
		ctype = "application/octet-stream"
	}
	fileHeaders(w, ctype)
	http.ServeFile(w, r, abs)
}
