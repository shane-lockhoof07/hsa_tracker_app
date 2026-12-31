package ocr

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"hsa-app/internal/ai"
)

// workerServer answers a reading, after passing what it got to check.
func workerServer(t testing.TB, check func(r *http.Request)) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(r)
		io.WriteString(w, `{"result":{"vendor":"Sample"}}`)
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL)
}

func TestReadSendsTheFileAndTheSpec(t *testing.T) {
	want := bytes.Repeat([]byte("made-up receipt "), 100_000)
	c := workerServer(t, func(r *http.Request) {
		if r.ContentLength < int64(len(want)) || len(r.TransferEncoding) > 0 {
			t.Errorf("no length sent: %d %v", r.ContentLength, r.TransferEncoding)
		}
		f, h, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		got, _ := io.ReadAll(f)
		if !bytes.Equal(got, want) || h.Filename != `a "b".png` {
			t.Errorf("%d bytes, name %q", len(got), h.Filename)
		}
		if spec := r.FormValue("spec"); !bytes.Contains([]byte(spec), []byte(`"model":"m"`)) {
			t.Errorf("spec %q", spec)
		}
	})
	r, err := c.Read(context.Background(), ai.Spec{Kind: "tesseract", Model: "m"}, `a "b".png`, want)
	if err != nil || r.Result.Vendor != "Sample" {
		t.Fatal(r, err)
	}
}

// Sending a receipt must not copy it.
func TestReadDoesNotCopyTheFile(t *testing.T) {
	data := make([]byte, 20<<20)
	c := workerServer(t, func(r *http.Request) { io.Copy(io.Discard, r.Body) })
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if _, err := c.Read(context.Background(), ai.Spec{}, "r.png", data); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if n := after.TotalAlloc - before.TotalAlloc; n > 5<<20 {
		t.Fatalf("allocated %d MB for a 20 MB file", n>>20)
	}
}
