package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hsa-app/internal/jobs"
	"hsa-app/internal/ocr"
	"hsa-app/internal/store"
)

func conf(v float64) *float64 { return &v }

func TestUploadStoresReadingOneAndQueuesTheNight(t *testing.T) {
	w := newWorld(t)
	w.reader.res.Confidence = conf(0.5)
	id := w.newReceipt("1")
	got := w.get(id)
	if !got.NeedsReview || *got.ReviewReason != "low_confidence" || got.Locked {
		t.Fatalf("%+v", got)
	}
	ex := decode[map[string]json.RawMessage](t, w.do("viewer", "GET", "/api/receipts/"+id+"/extractions", nil, ""))
	var exts []store.Extraction
	json.Unmarshal(ex["extractions"], &exts)
	if len(exts) != 1 || exts[0].Version != 1 || exts[0].Tier != "fast" || exts[0].Model != "claude-haiku-5-5" {
		t.Fatalf("%+v", exts)
	}
	counts, _ := w.jobs.Counts(context.Background())
	if counts["pending"] != 1 {
		t.Fatalf("%v", counts)
	}
}

func TestStrongOnlyQueuesNothing(t *testing.T) {
	w := newWorld(t)
	pid := w.provider
	w.json("admin", "PUT", "/api/admin/ai/routes/read_receipt", map[string]any{"policy": "strong_only", "fast_provider_id": pid, "strong_provider_id": pid})
	w.newReceipt("1")
	if counts, _ := w.jobs.Counts(context.Background()); counts["pending"] != 0 {
		t.Fatal(counts)
	}
}

func TestAgreeingReadingClearsLowConfidence(t *testing.T) {
	w := newWorld(t)
	w.reader.res.Confidence = conf(0.5)
	id := w.newReceipt("1")
	strong := *w.reader.res
	strong.Confidence = conf(0.97)
	w.reader.strong = &strong
	if n := w.runJobs(); n != 1 {
		t.Fatal(n)
	}
	got := w.get(id)
	if got.NeedsReview || *got.Confidence != 0.97 || got.TotalAmount != 12.34 {
		t.Fatalf("%+v", got)
	}
}

func TestUntouchedReceiptTakesTheStrongReading(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	w.reader.strong = &ocr.Result{Vendor: "CVS Pharmacy", Amount: 21.43, Date: "02/28/2025", HSAStatus: "Partially"}
	w.runJobs()
	got := w.get(id)
	if got.Vendor != "CVS Pharmacy" || got.TotalAmount != 21.43 || got.Date != "2025-02-28" || got.HSAStatus != "Partially" ||
		*got.ReviewReason != "refined" {
		t.Fatalf("%+v", got)
	}
	// The year changed, so the file moved with it.
	if fs := w.files(); len(fs) != 1 || !strings.HasPrefix(fs[0], "unused/2025/") {
		t.Fatalf("%v", fs)
	}
}

func TestAPersonsEditIsNeverOverwritten(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	w.json("owner", "PUT", "/api/receipts/"+id, map[string]any{"vendor": "My Pharmacy", "total_amount": 12.00})
	w.reader.strong = &ocr.Result{Vendor: "CVS", Amount: 21.43, Date: "03/15/2026", HSAStatus: "Yes"}
	w.runJobs()
	got := w.get(id)
	if got.Vendor != "My Pharmacy" || got.TotalAmount != 12 || !got.Locked {
		t.Fatalf("a locked receipt changed: %+v", got)
	}
	if *got.ReviewReason != "suggestion" || !strings.Contains(string(got.Suggestion), `"vendor":"CVS"`) {
		t.Fatalf("%+v %s", got, got.Suggestion)
	}
	// Accepting applies it and clears the flag.
	acc := decode[receiptJSON](t, w.json("contributor", "POST", "/api/receipts/"+id+"/suggestion", map[string]string{"action": "accept"}))
	if acc.Vendor != "CVS" || acc.TotalAmount != 21.43 || acc.NeedsReview || string(acc.Suggestion) != "null" {
		t.Fatalf("%+v", acc)
	}
	labels, _ := w.srv.Store.Labels(context.Background(), 0)
	fields := map[string]bool{}
	for _, l := range labels {
		fields[l.Kind+":"+l.Field] = true
	}
	if !fields["corrected:vendor"] || !fields["corrected:total"] {
		t.Fatalf("%v", fields)
	}
}

func TestDismissingASuggestion(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	w.do("owner", "POST", "/api/receipts/"+id+"/confirm", nil, "")
	w.reader.strong = &ocr.Result{Vendor: "Wrong", Amount: 99, Date: "03/15/2026", HSAStatus: "Yes"}
	w.runJobs()
	got := decode[receiptJSON](t, w.json("owner", "POST", "/api/receipts/"+id+"/suggestion", map[string]string{"action": "dismiss"}))
	if got.Vendor != "Pharmacy" || got.TotalAmount != 12.34 || got.NeedsReview {
		t.Fatalf("%+v", got)
	}
	if r := w.json("owner", "POST", "/api/receipts/"+id+"/suggestion", map[string]string{"action": "accept"}); r.Code != 404 {
		t.Fatal("no suggestion left")
	}
}

func TestLimitDefersTheNightWithoutUsingAnAttempt(t *testing.T) {
	w := newWorld(t)
	w.newReceipt("1")
	w.ai.SetUserLimit(context.Background(), w.ids["owner"], 0)
	w.runJobs()
	var status, last string
	var attempts int
	var notBefore string
	w.srv.Store.DB.QueryRow(`SELECT status, attempts, last_error, not_before FROM jobs`).Scan(&status, &attempts, &last, &notBefore)
	nb, _ := time.Parse(time.RFC3339Nano, notBefore)
	if status != "pending" || attempts != 0 || !strings.Contains(last, "limit") || time.Until(nb) < 23*time.Hour {
		t.Fatalf("%s %d %s %s", status, attempts, last, notBefore)
	}
}

func TestDeletedReceiptsAreNotRefined(t *testing.T) {
	w := newWorld(t)
	id := w.newReceipt("1")
	w.do("owner", "DELETE", "/api/receipts/"+id, nil, "")
	calls := len(w.reader.specs)
	w.runJobs()
	if len(w.reader.specs) != calls {
		t.Fatal("a deleted receipt was read again")
	}
}

func TestLineItemLabels(t *testing.T) {
	w := newWorld(t)
	w.reader.res.LineItems = []ocr.LineItem{
		{Description: "Ibuprofen", Amount: 10, HSAQualified: true, Reason: "OTC"},
		{Description: "Vitamin D", Amount: 8, HSAQualified: false, Reason: "supplement"},
		{Description: "Gum", Amount: 2, HSAQualified: true, Reason: "?"}}
	id := w.newReceipt("1")
	r := w.json("contributor", "PUT", "/api/receipts/"+id+"/items", map[string]any{"items": []map[string]any{
		{"index": 0, "hsa_qualified": true}, {"index": 1, "hsa_qualified": true}, {"index": 2, "hsa_qualified": false}}})
	got := decode[map[string]map[string]int](t, r)["labelled"]
	if got["confirmed"] != 1 || got["false_negative"] != 1 || got["false_positive"] != 1 {
		t.Fatalf("%v", got)
	}
	if r := w.json("contributor", "PUT", "/api/receipts/"+id+"/items", map[string]any{"items": []map[string]any{{"index": 9, "hsa_qualified": true}}}); r.Code != 400 {
		t.Fatal("unknown item")
	}
	if !w.get(id).Locked {
		t.Fatal("labelling locks the receipt")
	}
}

func TestScheduleWindow(t *testing.T) {
	denver := jobs.Schedule{Window: "01:00-06:00", Timezone: "America/Denver"}
	// 09:30 UTC in winter is 02:30 in Denver: open there, closed in UTC terms.
	at := time.Date(2026, 1, 10, 9, 30, 0, 0, time.UTC)
	if !denver.Open(at) || (jobs.Schedule{Window: "01:00-06:00", Timezone: "UTC"}).Open(at) {
		t.Fatal("time zone")
	}
	night := jobs.Schedule{Window: "22:00-04:00", Timezone: "UTC"}
	if !night.Open(time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)) || night.Open(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("across midnight")
	}
	for _, bad := range []jobs.Schedule{{Window: "1am-6am", Timezone: "UTC"}, {Window: "01:00-01:00", Timezone: "UTC"},
		{Window: "01:00-06:00", Timezone: "Mars/Olympus"}, {Window: "01:00-06:00", Timezone: ""}} {
		if bad.Validate() == "" {
			t.Errorf("%+v should be invalid", bad)
		}
	}
	w := newWorld(t)
	if r := w.json("admin", "PUT", "/api/admin/jobs/schedule", map[string]string{"window": "01:00-06:00", "timezone": "Nowhere"}); r.Code != 422 {
		t.Fatal(r.Code)
	}
	r := w.json("admin", "PUT", "/api/admin/jobs/schedule", map[string]string{"window": "02:00 - 05:00", "timezone": "America/Denver"})
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"window":"02:00-05:00"`) {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
}

func TestJobsWaitForTheWindowOrTheDeadline(t *testing.T) {
	w := newWorld(t)
	w.newReceipt("1")
	ctx := context.Background()
	now := time.Now().UTC() // the job was queued just now, deadline in 48 h
	if j, _ := w.jobs.Claim(ctx, now, false); j != nil {
		t.Fatal("ran outside the window before its deadline")
	}
	if j, _ := w.jobs.Claim(ctx, now, true); j == nil {
		t.Fatal("inside the window it runs")
	}
	w.srv.Store.DB.Exec(`UPDATE jobs SET status = 'pending', locked_until = NULL`)
	if j, _ := w.jobs.Claim(ctx, now.Add(72*time.Hour), false); j == nil {
		t.Fatal("past its deadline it runs anyway")
	}
}
