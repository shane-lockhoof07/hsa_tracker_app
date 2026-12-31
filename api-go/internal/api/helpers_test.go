package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/audit"
	"hsa-app/internal/auth"
	"hsa-app/internal/crypto"
	"hsa-app/internal/db"
	"hsa-app/internal/files"
	"hsa-app/internal/jobs"
	"hsa-app/internal/ocr"
	"hsa-app/internal/refine"
	"hsa-app/internal/store"
	"hsa-app/internal/updater"
	"hsa-app/internal/users"
)

// fakeWorker stands in for service-ocr. The real ocr.Runner sits in front of
// it, so settings resolution, spend limits and call accounting are real.
type fakeWorker struct {
	res     *ocr.Result
	strong  *ocr.Result // if set, what the strong model (Sonnet) reads
	err     error
	testErr error
	specs   []ai.Spec
	during  func() // if set, happens while the strong model is reading
}

func (f *fakeWorker) Read(_ context.Context, spec ai.Spec, _ string, _ []byte) (*ocr.Reading, error) {
	f.specs = append(f.specs, spec)
	if f.err != nil {
		return nil, f.err
	}
	res := f.res
	if f.strong != nil && spec.Model == "claude-sonnet-5-5" {
		res = f.strong
		if f.during != nil {
			f.during()
		}
	}
	r := &ocr.Reading{Result: *res, Model: spec.Model, PromptVersion: "test"}
	r.Usage.InputTokens, r.Usage.OutputTokens = 1000, 200
	return r, nil
}

func (f *fakeWorker) Test(context.Context, ai.Spec) error { return f.testErr }

const pngMagic = "\x89PNG\r\n\x1a\n"

const testMasterKeys = "1:AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8="
const fakeAnthropicKey = "sk-ant-api03-THIS-IS-A-FAKE-TEST-KEY-wxyz" // gitleaks:allow

// world is a fresh database with people and one account:
//
//	owner, contributor, viewer: members of account "Family HSA"
//	stranger: a member with no access to it
//	admin: a global admin who is NOT a member of it
type world struct {
	t       *testing.T
	srv     *Server
	h       http.Handler
	reader  *fakeWorker
	ai      *ai.Store
	jobs    *jobs.Queue
	provider int64
	root    string
	account int64
	ids     map[string]string // persona -> user id
	tokens  map[string]string // persona -> session token
}

// testHash is a real hash of a password no test uses; sessions are made
// directly, and tests that sign in set their own password.
var testHash, _ = auth.Hash(context.Background(), "not-a-password-any-test-uses")

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "hsa.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx := context.Background()
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "receipts")
	fs := files.Store{Root: root}
	fs.Ensure()
	rd := &fakeWorker{res: &ocr.Result{Vendor: "Pharmacy", Amount: 12.34, Date: "03/15/2026", HSAStatus: "Yes", RawText: "TOTAL 12.34"}}
	keys, err := crypto.Parse(testMasterKeys)
	if err != nil {
		t.Fatal(err)
	}
	aiStore := &ai.Store{DB: conn, Keys: keys}
	allowAll := func(_ context.Context, _, u string) (string, error) { return u, nil }
	us := users.Store{DB: conn}
	sess := &auth.Sessions{DB: conn, IdleTTL: 14 * 24 * time.Hour, AbsoluteTTL: 30 * 24 * time.Hour, Secure: true}
	s := &Server{Store: store.Store{DB: conn}, Users: us, Sessions: sess, Audit: audit.Log{DB: conn},
		Files: fs, AI: aiStore, Reader: &ocr.Runner{AI: aiStore, Worker: rd, CheckURL: allowAll}, Worker: rd,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:       func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
		LoginByIP: &auth.Window{Limit: 20, Span: 15 * time.Minute}, LoginByUser: &auth.Window{Limit: 5, Span: 15 * time.Minute}}
	queue := &jobs.Queue{DB: conn, Log: s.Log, DefaultSchedule: jobs.Schedule{Window: "01:00-06:00", Timezone: "UTC"},
		Handlers: map[string]jobs.Handler{refine.Kind: (&refine.Refiner{Store: s.Store, Files: fs, Reader: s.Reader}).Handle}}
	s.Jobs = queue
	s.Updates = &updater.Service{Version: "v9.8.7"}
	w := &world{t: t, srv: s, h: s.Handler(), reader: rd, ai: aiStore, jobs: queue, root: root, ids: map[string]string{}, tokens: map[string]string{}}
	for _, p := range []struct{ name, role string }{{"owner", "member"}, {"contributor", "member"},
		{"viewer", "member"}, {"stranger", "member"}, {"admin", "admin"}} {
		u, err := us.Create(ctx, p.name, p.name, testHash, p.role)
		if err != nil {
			t.Fatal(err)
		}
		w.ids[p.name] = u.ID
		tok, _ := sess.Create(ctx, u.ID, "test")
		w.tokens[p.name] = tok
	}
	key := fakeAnthropicKey
	pid, err := aiStore.SaveProvider(ctx, 0, ai.ProviderInput{Name: "Anthropic", Kind: ai.KindAnthropic, APIKey: &key}, w.ids["admin"])
	if err != nil {
		t.Fatal(err)
	}
	w.provider = pid
	aiStore.SaveRoute(ctx, ai.Route{Route: ai.ReadReceipt, Policy: ai.FastThenRefine, FastProvider: &pid, StrongProvider: &pid}, w.ids["admin"])
	a, _ := us.CreateAccount(ctx, "Family HSA", w.ids["owner"])
	w.account = a.ID
	us.SetMember(ctx, a.ID, w.ids["contributor"], users.Contributor)
	us.SetMember(ctx, a.ID, w.ids["viewer"], users.Viewer)
	return w
}

// do sends a request as persona ("" = signed out), with the CSRF header.
func (w *world) do(as, method, path string, body io.Reader, ctype string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	r.Header.Set(CSRFHeader, CSRFValue)
	if tok := w.tokens[as]; tok != "" {
		r.AddCookie(&http.Cookie{Name: auth.CookieName, Value: tok})
	}
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r)
	return rec
}

func (w *world) json(as, method, path string, v any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(v)
	return w.do(as, method, path, bytes.NewReader(b), "application/json")
}

func multipartBody(name string, data []byte) (*bytes.Buffer, string) {
	b := &bytes.Buffer{}
	mw := multipart.NewWriter(b)
	p, _ := mw.CreateFormFile("file", name)
	p.Write(data)
	mw.Close()
	return b, mw.FormDataContentType()
}

func (w *world) upload(as, name string, data []byte) *httptest.ResponseRecorder {
	// Uploads must really be images: give placeholder bytes a PNG signature
	// (a test that means to send junk names it .exe).
	if _, _, ok := files.Sniff(data); !ok && !strings.HasSuffix(name, ".exe") {
		data = append([]byte(pngMagic), data...)
	}
	b, ct := multipartBody(name, data)
	return w.do(as, "POST", w.acct("/receipts"), b, ct)
}

func (w *world) acct(suffix string) string {
	return "/api/accounts/" + strconv.FormatInt(w.account, 10) + suffix
}

// newReceipt uploads one receipt as the owner and returns its id.
func (w *world) newReceipt(data string) string {
	r := w.upload("owner", "r.png", []byte(data))
	if r.Code != 201 {
		w.t.Fatalf("upload: %d %s", r.Code, r.Body)
	}
	return strconv.FormatInt(decode[receiptJSON](w.t, r).ID, 10)
}

func (w *world) files() []string {
	var out []string
	filepath.WalkDir(w.root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(w.root, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(out)
	return out
}

func decode[T any](t *testing.T, r *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
		t.Fatalf("bad JSON %q: %v", r.Body.String(), err)
	}
	return v
}

// runJobs runs every queued job now, as "Run queued jobs now" would.
func (w *world) runJobs() int {
	ctx := context.Background()
	w.jobs.RunPendingNow(ctx)
	n := 0
	for {
		ran, err := w.jobs.RunOne(ctx)
		if err != nil {
			w.t.Fatal(err)
		}
		if !ran {
			return n
		}
		n++
	}
}

func (w *world) get(id string) receiptJSON {
	return decode[receiptJSON](w.t, w.do("owner", "GET", "/api/receipts/"+id, nil, ""))
}
