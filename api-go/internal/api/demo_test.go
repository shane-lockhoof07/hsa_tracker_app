package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hsa-app/internal/auth"
	"hsa-app/internal/demo"
	"hsa-app/internal/jobs"
	"hsa-app/internal/refine"
	"hsa-app/internal/store"
)

// demoWorld turns a test world into the demo, built the way main does it.
func demoWorld(t *testing.T) (*world, demo.World) {
	w := newWorld(t)
	reader := demo.NewReader(w.ai)
	w.srv.Reader = reader
	refiner := &refine.Refiner{Store: w.srv.Store, Files: w.srv.Files, Reader: reader}
	w.jobs.Handlers[refine.Kind] = refiner.Handle
	w.srv.Demo, w.srv.DemoAccounts = true, demo.Accounts
	w.srv.DemoAll = &auth.Window{Limit: 300, Span: time.Minute}
	w.srv.DemoWrites = &auth.Window{Limit: 40, Span: time.Minute}
	conn := w.srv.Store.DB
	world := demo.World{DB: conn, Files: w.srv.Files,
		Upload: func(ctx context.Context, aid int64, uid string, s demo.Sample) (store.Receipt, error) {
			return w.srv.AddReceipt(ctx, aid, uid, "receipt.png", s.Image())
		},
		Refine: func(ctx context.Context, rid int64, uid string) error {
			var jobID int64
			conn.QueryRow(`SELECT id FROM jobs WHERE status = 'pending' AND payload LIKE ?`, fmt.Sprintf(`%%"receipt_id":%d}%%`, rid)).Scan(&jobID)
			p, _ := json.Marshal(refine.Payload{ReceiptID: rid})
			return refiner.Handle(ctx, jobs.Job{ID: jobID, Kind: refine.Kind, Payload: p, UserID: uid})
		}}
	if err := world.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The old personas are gone; sign the demo people in.
	for _, a := range demo.Accounts {
		r := w.json("", "POST", "/api/auth/login", map[string]string{"username": a.Username, "password": a.Password})
		if r.Code != 200 {
			t.Fatalf("demo sign-in %s: %d", a.Username, r.Code)
		}
		w.tokens[a.Username] = r.Result().Cookies()[0].Value
	}
	var aid int64
	conn.QueryRow(`SELECT id FROM accounts`).Scan(&aid)
	w.account = aid
	return w, world
}

func byVendor(t *testing.T, w *world) map[string]receiptJSON {
	out := map[string]receiptJSON{}
	for _, r := range decode[[]receiptJSON](t, w.do("riley", "GET", w.acct("/receipts"), nil, "")) {
		out[r.Vendor] = r
	}
	return out
}

func TestDemoTellsTheStory(t *testing.T) {
	w, _ := demoWorld(t)
	rs := byVendor(t, w)
	if len(rs) != len(demo.Samples) {
		t.Fatalf("%d receipts: %v", len(rs), rs)
	}
	if wg := rs["Walgreens"]; wg.TotalAmount != 24.28 || *wg.ReviewReason != "refined" {
		t.Fatalf("the overnight pass corrects the misread: %+v", wg)
	}
	if dental := rs["Mountain Dental Group"]; dental.TotalAmount != 95 || !dental.Locked || !strings.Contains(string(dental.Suggestion), "120") {
		t.Fatalf("a person's edit only gets a suggestion: %+v %s", dental, dental.Suggestion)
	}
	if !rs["Eye Care Center"].Used || rs["CVS Pharmacy"].NeedsReview {
		t.Fatal("used / clean")
	}
	if uc := rs["City Urgnt Care"]; *uc.ReviewReason != "low_confidence" {
		t.Fatalf("the newest is still waiting for its night: %+v", uc)
	}
	counts, _ := w.jobs.Counts(context.Background())
	if counts["pending"] != 1 {
		t.Fatalf("%v", counts)
	}
	var cost, calls int
	w.srv.Store.DB.QueryRow(`SELECT COUNT(*), COALESCE(SUM(cost_micros), 0) FROM ai_calls`).Scan(&calls, &cost)
	if calls == 0 || cost != 0 {
		t.Fatalf("calls %d, cost %d: the demo never costs anything", calls, cost)
	}
	// Running the queued job finishes the story.
	w.runJobs()
	if uc := byVendor(t, w)["City Urgent Care"]; uc.ID == 0 {
		t.Fatal("the last receipt was refined")
	}
}

func TestDemoResetIsRepeatable(t *testing.T) {
	w, world := demoWorld(t)
	w.upload("riley", "mine.png", []byte("a visitor upload"))
	if err := world.Reset(context.Background()); err != nil {
		t.Fatal(err)
	}
	var n int
	w.srv.Store.DB.QueryRow(`SELECT COUNT(*) FROM receipts`).Scan(&n)
	if n != len(demo.Samples) {
		t.Fatalf("%d receipts after reset", n)
	}
	if fs := w.files(); len(fs) != len(demo.Samples) {
		t.Fatalf("visitor files must go too: %v", fs)
	}
}

func TestDemoRefusesAccountAndSystemChanges(t *testing.T) {
	w, _ := demoWorld(t)
	refused := []struct{ who, method, path string }{
		{"riley", "POST", "/api/auth/password"},
		{"riley", "POST", "/api/auth/logout-everywhere"},
		{"riley", "POST", w.acct("/members")},
		{"riley", "POST", "/api/accounts"},
		{"admin", "POST", "/api/admin/users"},
		{"admin", "POST", "/api/admin/ai/providers"},
		{"admin", "PUT", "/api/admin/jobs/schedule"},
	}
	for _, c := range refused {
		r := w.json(c.who, c.method, c.path, map[string]string{})
		if r.Code != 403 || !strings.Contains(r.Body.String(), "demo") {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.Code, r.Body)
		}
	}
	// Uploading and reviewing still work, at no cost.
	if r := w.upload("riley", "mine.png", []byte("x")); r.Code != 201 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	info := decode[map[string]any](t, w.do("", "GET", "/api/demo", nil, ""))
	if info["enabled"] != true || len(info["accounts"].([]any)) != 3 {
		t.Fatalf("%v", info)
	}
}

func TestDemoBudgets(t *testing.T) {
	w, _ := demoWorld(t)
	w.srv.DemoWrites.Limit = 3
	var codes []int
	for i := 0; i < 5; i++ {
		codes = append(codes, w.upload("riley", "r.png", []byte{byte(i)}).Code)
	}
	if codes[3] != 429 {
		t.Fatalf("%v", codes)
	}
}
