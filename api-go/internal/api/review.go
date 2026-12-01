package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/files"
	"hsa-app/internal/jobs"
	"hsa-app/internal/money"
	"hsa-app/internal/ocr"
	"hsa-app/internal/refine"
	"hsa-app/internal/store"
)

func strp(s string) *string { return &s }

// afterUpload stores the fast reading as version 1, flags a shaky one, and
// queues the overnight pass when the route's policy asks for it.
func (s *Server) afterUpload(ctx context.Context, userID string, rec *store.Receipt, reading *ocr.Reading) {
	conv := refine.ToReading(reading.Result, rec.Date)
	ext := store.Extraction{ReceiptID: rec.ID, Tier: reading.Tier, ProviderKind: reading.Kind, Model: reading.Model,
		PromptVersion: reading.PromptVersion, Result: conv, CostMicros: reading.CostMicros}
	if err := s.Store.AddExtraction(ctx, &ext); err != nil {
		s.Log.Error("could not store the reading", "receipt", rec.ID, "err", err)
		return
	}
	s.Store.SetExtraction(ctx, rec.ID, ext.ID, conv.Confidence)
	rec.ExtractionID, rec.Confidence = &ext.ID, conv.Confidence
	if conv.Confidence != nil && *conv.Confidence < refine.LowConfidence {
		s.Store.SetReview(ctx, rec.ID, true, strp("low_confidence"))
		rec.NeedsReview, rec.ReviewReason = true, strp("low_confidence")
	}
	if s.Jobs == nil || reading.Tier != ai.Fast {
		return
	}
	if policy, err := s.AI.Policy(ctx, ai.ReadReceipt); err == nil && policy == ai.FastThenRefine {
		acct := rec.AccountID
		if _, err := s.Jobs.Enqueue(ctx, refine.Kind, refine.Payload{ReceiptID: rec.ID}, userID, &acct); err != nil {
			s.Log.Error("could not queue the overnight pass", "receipt", rec.ID, "err", err)
		}
	}
}

// labelEdits records a person's corrections to the reading's fields.
func (s *Server) labelEdits(r *http.Request, rq *req, before, after store.Receipt) {
	ctx := r.Context()
	add := func(field string, b, a any) {
		s.Store.AddLabel(ctx, store.Label{ReceiptID: after.ID, ExtractionID: before.ExtractionID, Kind: "corrected",
			Field: field, Before: b, After: a, ByUser: rq.User.ID})
	}
	if !strings.EqualFold(before.Vendor, after.Vendor) {
		add("vendor", before.Vendor, after.Vendor)
	}
	if before.Date != after.Date {
		add("date", before.Date, after.Date)
	}
	if before.Total != after.Total {
		add("total", before.Total.Dollars(), after.Total.Dollars())
	}
	if before.Status != after.Status {
		add("status", before.Status, after.Status)
	}
}

// extractions: every reading of the receipt, with the labels on it, for the
// review panel.
func (s *Server) extractions(w http.ResponseWriter, r *http.Request, rq *req) {
	exts, err := s.Store.Extractions(r.Context(), rq.Receipt.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	labels, err := s.Store.Labels(r.Context(), rq.Receipt.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	// Who labelled is internal; the panel only needs what was said.
	for i := range labels {
		labels[i].ByUser = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{"receipt": toJSON(*rq.Receipt), "extractions": exts, "labels": labels})
}

// confirm: the person says the current values are right.
func (s *Server) confirm(w http.ResponseWriter, r *http.Request, rq *req) {
	ctx := r.Context()
	rec := *rq.Receipt
	s.Store.AddLabel(ctx, store.Label{ReceiptID: rec.ID, ExtractionID: rec.ExtractionID, Kind: "confirmed", ByUser: rq.User.ID})
	now := s.now().UTC()
	if err := s.Store.Lock(ctx, rec.ID, now); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.Store.SetReview(ctx, rec.ID, false, nil)
	s.Store.SetSuggestion(ctx, rec.ID, nil)
	got, _ := s.Store.Get(ctx, rec.ID)
	writeJSON(w, http.StatusOK, toJSON(got))
}

// suggestion: accept or dismiss what the overnight pass proposed.
func (s *Server) suggestion(w http.ResponseWriter, r *http.Request, rq *req) {
	ctx := r.Context()
	rec := *rq.Receipt
	var in struct{ Action string }
	if !readJSON(r, &in) || (in.Action != "accept" && in.Action != "dismiss") {
		s.fail(w, http.StatusBadRequest, `Action must be "accept" or "dismiss"`, nil)
		return
	}
	if rec.Suggestion == nil {
		notFound(w, "Suggestion")
		return
	}
	var sug store.Reading
	if err := json.Unmarshal([]byte(*rec.Suggestion), &sug); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	exts, _ := s.Store.Extractions(ctx, rec.ID)
	var latest *int64
	if n := len(exts); n > 0 {
		latest = &exts[n-1].ID
	}
	if in.Action == "accept" {
		before := rec
		total, err := money.FromFloat(sug.Total)
		if err != nil || !store.ValidStatus(sug.Status) {
			s.fail(w, http.StatusConflict, "The suggestion is unusable", nil)
			return
		}
		rec.Vendor, rec.Date, rec.Total, rec.Status = sug.Vendor, sug.Date, total, sug.Status
		if rec.Year() != before.Year() && !rec.Used && rec.DeletedAt == nil && rec.ImagePath != "" {
			moved, err := s.Files.Move(rec.ImagePath, files.Unused, rec.Year())
			if err != nil {
				s.fail(w, 500, "", err)
				return
			}
			rec.ImagePath = moved
		}
		if err := s.Store.Update(ctx, rec); err != nil {
			s.undoMove(rec.ImagePath, before.ImagePath)
			s.fail(w, 500, "", err)
			return
		}
		// The suggested reading was right: label it confirmed, and record
		// what the person's earlier values got wrong.
		s.labelEdits(r, rq, before, rec)
		if latest != nil {
			s.Store.SetExtraction(ctx, rec.ID, *latest, sug.Confidence)
		}
	} else {
		// The person's values stand; the suggested reading was wrong.
		s.Store.AddLabel(ctx, store.Label{ReceiptID: rec.ID, ExtractionID: latest, Kind: "corrected",
			Field: "suggestion_dismissed", Before: sug, ByUser: rq.User.ID})
	}
	s.Store.SetSuggestion(ctx, rec.ID, nil)
	s.Store.SetReview(ctx, rec.ID, false, nil)
	s.Store.Lock(ctx, rec.ID, s.now().UTC())
	got, _ := s.Store.Get(ctx, rec.ID)
	writeJSON(w, http.StatusOK, toJSON(got))
}

// labelItems records the person's verdict on individual line items of the
// current reading: the per-item training signal.
func (s *Server) labelItems(w http.ResponseWriter, r *http.Request, rq *req) {
	ctx := r.Context()
	rec := *rq.Receipt
	var in struct {
		Items []struct {
			Index        int  `json:"index"`
			HSAQualified bool `json:"hsa_qualified"`
		} `json:"items"`
	}
	if !readJSON(r, &in) || len(in.Items) == 0 || len(in.Items) > 500 {
		s.fail(w, http.StatusBadRequest, "Give items: [{index, hsa_qualified}]", nil)
		return
	}
	if rec.ExtractionID == nil {
		s.fail(w, http.StatusConflict, "This receipt has no stored reading to label", nil)
		return
	}
	exts, err := s.Store.Extractions(ctx, rec.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	var items []store.LineItem
	for _, e := range exts {
		if e.ID == *rec.ExtractionID {
			items = e.Result.LineItems
		}
	}
	counts := map[string]int{}
	for _, it := range in.Items {
		if it.Index < 0 || it.Index >= len(items) {
			s.fail(w, http.StatusBadRequest, "Item "+strconv.Itoa(it.Index)+" doesn't exist in the reading", nil)
			return
		}
	}
	for _, it := range in.Items {
		said := items[it.Index].HSAQualified
		kind := "confirmed"
		switch {
		case said && !it.HSAQualified:
			kind = "false_positive"
		case !said && it.HSAQualified:
			kind = "false_negative"
		}
		idx := it.Index
		s.Store.AddLabel(ctx, store.Label{ReceiptID: rec.ID, ExtractionID: rec.ExtractionID, ItemIndex: &idx, Kind: kind,
			Field: "hsa_qualified", Before: said, After: it.HSAQualified, ByUser: rq.User.ID})
		counts[kind]++
	}
	s.Store.Lock(ctx, rec.ID, s.now().UTC())
	writeJSON(w, http.StatusOK, map[string]any{"labelled": counts})
}

// ----------------------------------------------------------------- jobs --

func (s *Server) adminJobs(w http.ResponseWriter, r *http.Request, rq *req) {
	ctx := r.Context()
	counts, err := s.Jobs.Counts(ctx)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	sched, err := s.Jobs.Schedule(ctx)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"counts": counts, "window": sched.Window, "timezone": sched.Timezone,
		"window_open_now": sched.Open(time.Now())})
}

func (s *Server) adminSetSchedule(w http.ResponseWriter, r *http.Request, rq *req) {
	var in jobs.Schedule
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	in.Window = strings.ReplaceAll(in.Window, " ", "")
	if problem := in.Validate(); problem != "" {
		s.fail(w, http.StatusUnprocessableEntity, problem, nil)
		return
	}
	if err := s.Jobs.SetSchedule(r.Context(), in); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "jobs.schedule_set", "", "", map[string]any{"window": in.Window, "timezone": in.Timezone})
	s.adminJobs(w, r, rq)
}

func (s *Server) adminRunNow(w http.ResponseWriter, r *http.Request, rq *req) {
	n, err := s.Jobs.RunPendingNow(r.Context())
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "jobs.run_now", "", "", map[string]any{"jobs": n})
	writeJSON(w, http.StatusOK, map[string]any{"queued_now": n})
}
