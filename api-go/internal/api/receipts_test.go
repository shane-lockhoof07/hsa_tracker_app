package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"hsa-app/internal/ocr"
)

func TestUploadStoresUnderTheReceiptYear(t *testing.T) {
	w := newWorld(t)
	r := w.upload("contributor", "my receipt.JPG", []byte("image-1"))
	if r.Code != 201 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	got := decode[receiptJSON](t, r)
	if got.TotalAmount != 12.34 || got.Date != "2026-03-15" || got.HSAStatus != "Yes" || !got.HSAQualified || !got.HasImage {
		t.Fatalf("%+v", got)
	}
	fs := w.files()
	if len(fs) != 1 || !strings.HasPrefix(fs[0], "unused/2026/") || !strings.HasSuffix(fs[0], "_my_receipt.png") {
		t.Fatalf("files %v", fs)
	}
	body := w.do("viewer", "GET", w.acct("/receipts"), nil, "").Body.String()
	for _, secret := range []string{"TOTAL 12.34", "unused/", "image_hash", "raw_text"} {
		if strings.Contains(body, secret) {
			t.Errorf("list leaks %q: %s", secret, body)
		}
	}
}

func TestDuplicatesAreRefusedAndLeaveNoFiles(t *testing.T) {
	w := newWorld(t)
	w.upload("owner", "a.png", []byte("same-bytes"))
	if r := w.upload("owner", "b.png", []byte("same-bytes")); r.Code != 409 {
		t.Fatalf("same image: %d", r.Code)
	}
	if r := w.upload("owner", "c.png", []byte("other-bytes")); r.Code != 409 || !strings.Contains(r.Body.String(), "similar receipt") {
		t.Fatalf("same data: %d %s", r.Code, r.Body)
	}
	if fs := w.files(); len(fs) != 1 {
		t.Fatalf("duplicates must not leave files behind: %v", fs)
	}
}

func TestFailedReadingLeavesNoFile(t *testing.T) {
	w := newWorld(t)
	w.reader.err = errors.New("model down: sk-secret-detail")
	r := w.upload("owner", "a.png", []byte("x"))
	if r.Code != http.StatusBadGateway || strings.Contains(r.Body.String(), "sk-secret") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	w.reader.err, w.reader.res = nil, &ocr.Result{Vendor: "X", Amount: -5}
	if r := w.upload("owner", "a.png", []byte("y")); r.Code != http.StatusUnprocessableEntity {
		t.Fatalf("negative amount: %d", r.Code)
	}
	if fs := w.files(); len(fs) != 0 {
		t.Fatalf("orphans: %v", fs)
	}
}

func TestFailedInsertRemovesTheFile(t *testing.T) {
	w := newWorld(t)
	if _, err := w.srv.Store.DB.Exec(`CREATE TRIGGER no_insert BEFORE INSERT ON receipts
		BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	if r := w.upload("owner", "a.png", []byte("1")); r.Code != 500 || strings.Contains(r.Body.String(), "disk full") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if fs := w.files(); len(fs) != 0 {
		t.Fatalf("orphan left behind: %v", fs)
	}
}

func TestUploadRejectsUnknownTypesAndHugeFiles(t *testing.T) {
	w := newWorld(t)
	if r := w.upload("owner", "evil.exe", []byte("MZ")); r.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("%d", r.Code)
	}
	if r := w.upload("owner", "big.png", bytes.Repeat([]byte("a"), MaxUpload+10)); r.Code < 400 {
		t.Fatalf("%d", r.Code)
	}
}

func TestMarkUsedMovesTheFileAndBack(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	got := decode[receiptJSON](t, w.json("contributor", "PUT", "/api/receipts/"+id, map[string]any{"used": true, "use_reason": "June claim"}))
	if !got.Used || got.UsedDate == nil || *got.UseReason != "June claim" {
		t.Fatalf("%+v", got)
	}
	if fs := w.files(); len(fs) != 1 || !strings.HasPrefix(fs[0], "used/2026/") {
		t.Fatalf("%v", fs)
	}
	got = decode[receiptJSON](t, w.json("owner", "PUT", "/api/receipts/"+id, map[string]any{"used": false}))
	if got.Used || got.UsedDate != nil {
		t.Fatalf("%+v", got)
	}
	if fs := w.files(); len(fs) != 1 || !strings.HasPrefix(fs[0], "unused/2026/") {
		t.Fatalf("%v", fs)
	}
}

func TestUpdateValidates(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	for _, bad := range []map[string]any{{"hsa_status": "Maybe"}, {"total_amount": -1}, {"date": "15/03/2026"}, {"vendor": strings.Repeat("x", 300)}} {
		if r := w.json("owner", "PUT", "/api/receipts/"+id, bad); r.Code != 400 {
			t.Errorf("%v: %d", bad, r.Code)
		}
	}
	got := decode[receiptJSON](t, w.json("owner", "PUT", "/api/receipts/"+id,
		map[string]any{"hsa_status": "Partially", "total_amount": 4.5, "date": "2026-02-01T00:00:00Z"}))
	if got.HSAStatus != "Partially" || !got.HSAQualified || got.TotalAmount != 4.5 || got.Date != "2026-02-01" {
		t.Fatalf("%+v", got)
	}
}

func TestDeleteAndRestore(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	if r := w.do("owner", "DELETE", "/api/receipts/"+id, nil, ""); r.Code != 200 {
		t.Fatalf("%d", r.Code)
	}
	if fs := w.files(); len(fs) != 1 || !strings.HasPrefix(fs[0], "deleted/2026/") {
		t.Fatalf("%v", fs)
	}
	if list := decode[[]receiptJSON](t, w.do("owner", "GET", w.acct("/receipts"), nil, "")); len(list) != 0 {
		t.Fatal("deleted receipts are not listed")
	}
	if del := decode[[]receiptJSON](t, w.do("viewer", "GET", w.acct("/receipts/deleted"), nil, "")); len(del) != 1 {
		t.Fatal("but are in the deleted list")
	}
	if r := w.do("owner", "GET", "/api/receipts/"+id+"/file", nil, ""); r.Code != 200 || r.Body.String() != pngMagic+"1" {
		t.Fatalf("file %d", r.Code)
	}
	got := decode[receiptJSON](t, w.do("owner", "POST", "/api/receipts/"+id+"/restore", nil, ""))
	if got.DeletedAt != nil {
		t.Fatal("restore")
	}
	if fs := w.files(); len(fs) != 1 || !strings.HasPrefix(fs[0], "unused/2026/") {
		t.Fatalf("%v", fs)
	}
}

func TestReAddAfterDeleteIsAllowed(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	w.do("owner", "DELETE", "/api/receipts/"+id, nil, "")
	if r := w.upload("owner", "a.png", []byte("1")); r.Code != 201 {
		t.Fatalf("re-add after delete: %d %s", r.Code, r.Body)
	}
}

func TestDeductPicksTheBestFitFromEligibleReceipts(t *testing.T) {
	w := newWorld(t)
	for i, amt := range []float64{10, 25.5, 40, 7.25} {
		w.reader.res = &ocr.Result{Vendor: "V", Amount: amt, Date: "01/0" + string(rune('1'+i)) + "/2026", HSAStatus: "Yes"}
		w.upload("owner", "r.png", []byte{byte(i)})
	}
	w.reader.res = &ocr.Result{Vendor: "Groceries", Amount: 5, Date: "01/09/2026", HSAStatus: "No"}
	w.upload("owner", "n.png", []byte("no"))
	got := decode[[]receiptJSON](t, w.json("contributor", "POST", w.acct("/deduct"), map[string]any{"amount": 50}))
	var sum float64
	for _, r := range got {
		sum += r.TotalAmount
		if r.HSAStatus == "No" {
			t.Fatal("ineligible receipt chosen")
		}
	}
	if sum != 50 {
		t.Fatalf("sum %.2f", sum)
	}
}

func TestFileHeaders(t *testing.T) {
	w := newWorld(t)
	w.reader.res.Vendor = "PDF place"
	b, ct := multipartBody("scan.pdf", []byte("%PDF-1.4"))
	r := w.do("owner", "POST", w.acct("/receipts"), b, ct)
	id := decode[receiptJSON](t, r).ID
	r = w.do("viewer", "GET", "/api/receipts/"+strconv.FormatInt(id, 10)+"/file", nil, "")
	h := r.Header()
	if r.Code != 200 || h.Get("Content-Type") != "application/pdf" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("%d %v", r.Code, h)
	}
}

// An upload is held once: not in the form, then again while it is read.
func TestAnUploadIsHeldOnce(t *testing.T) {
	const size = 19 << 20
	body, ct := multipartBody("r.png", append([]byte(pngMagic), make([]byte, size)...))
	r := httptest.NewRequest("POST", "/", body)
	r.Header.Set("Content-Type", ct)
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	name, data, err := uploadedFile(r)
	runtime.ReadMemStats(&after)
	if err != nil || name != "r.png" || len(data) != size+len(pngMagic) {
		t.Fatal(name, len(data), err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > size+4<<20 {
		t.Fatalf("allocated %d MB for a 19 MB file", n>>20)
	}
}

func TestUploadsThatAreNotOneGoodFile(t *testing.T) {
	w := newWorld(t)
	form := func(field, name string, data []byte) (*bytes.Buffer, string) {
		b := &bytes.Buffer{}
		mw := multipart.NewWriter(b)
		mw.WriteField("note", "before the file")
		if name == "" {
			mw.WriteField(field, string(data))
		} else {
			p, _ := mw.CreateFormFile(field, name)
			p.Write(data)
		}
		mw.Close()
		return b, mw.FormDataContentType()
	}
	png := []byte(pngMagic + "x")
	for _, c := range []struct {
		why, field, name string
		data             []byte
		cut, want        int
	}{
		{"a good one", "file", "r.png", png, 0, 201},
		{"another field", "photo", "r.png", png, 0, 400},
		{"text, not a file", "file", "", png, 0, 400},
		{"empty", "file", "r.png", nil, 0, 400},
		{"just over the limit", "file", "r.png", make([]byte, MaxUpload+1), 0, 400},
		{"far over the limit", "file", "r.png", make([]byte, MaxUpload+2<<20), 0, 413},
		{"cut off", "file", "r.png", png, 20, 413},
	} {
		b, ct := form(c.field, c.name, c.data)
		b.Truncate(b.Len() - c.cut)
		if r := w.do("owner", "POST", w.acct("/receipts"), b, ct); r.Code != c.want {
			t.Errorf("%s: %d, want %d: %s", c.why, r.Code, c.want, r.Body)
		}
	}
	if r := w.do("owner", "POST", w.acct("/receipts"), strings.NewReader("{}"), "application/json"); r.Code != 413 {
		t.Errorf("not a form: %d", r.Code)
	}
}

// fakePreviews answers with small, or fails with err.
type fakePreviews struct {
	small []byte
	err   error
	got   []int64
}

func (f *fakePreviews) Preview(_ context.Context, photo io.Reader, size int64) ([]byte, error) {
	n, _ := io.Copy(io.Discard, photo)
	if n != size {
		return nil, fmt.Errorf("said %d bytes, sent %d", size, n)
	}
	f.got = append(f.got, n)
	return f.small, f.err
}

func TestPreviews(t *testing.T) {
	w := newWorld(t)
	fake := &fakePreviews{small: []byte("\xff\xd8\xffsmall")}
	w.srv.Previews = fake
	big := pngMagic + strings.Repeat("x", previewOver)
	get := func(id, what string) *httptest.ResponseRecorder {
		return w.do("viewer", "GET", "/api/receipts/"+id+"/"+what, nil, "")
	}
	id := w.newReceipt(big)
	r := get(id, "preview")
	if r.Code != 200 || r.Body.String() != string(fake.small) || r.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("%d %q %v", r.Code, r.Body, r.Header())
	}
	if len(fake.got) != 1 || fake.got[0] != int64(len(big)) {
		t.Fatalf("the worker got %v", fake.got)
	}
	// As private as the file itself.
	file := get(id, "file")
	for _, h := range []string{"Cache-Control", "Content-Security-Policy", "X-Content-Type-Options"} {
		if r.Header().Get(h) == "" || r.Header().Get(h) != file.Header().Get(h) {
			t.Errorf("%s: %q, the file has %q", h, r.Header().Get(h), file.Header().Get(h))
		}
	}
	// No preview: the original, as before.
	fake.err, fake.small = errors.New("the worker is down"), nil
	if r := get(id, "preview"); r.Code != 200 || r.Body.String() != big || r.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("%d, %d bytes, %v", r.Code, r.Body.Len(), r.Header())
	}
	// A small photo doesn't need one, and a PDF has none.
	n := len(fake.got)
	w.reader.res.Vendor = "Clinic"
	if r := get(w.newReceipt("tiny"), "preview"); r.Code != 200 || !strings.HasSuffix(r.Body.String(), "tiny") {
		t.Fatalf("%d %q", r.Code, r.Body)
	}
	w.reader.res.Vendor = "Dentist"
	if r := get(w.newReceipt("%PDF-1.4"+big), "preview"); r.Code != 415 {
		t.Fatalf("PDF: %d", r.Code)
	}
	if len(fake.got) != n {
		t.Fatal("asked the worker for nothing")
	}
}
