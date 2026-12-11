package api

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/ocr"
)

const fakeHubToken = "mh_THIS-IS-A-FAKE-MODEL-HUB-TOKEN-wxyz" // gitleaks:allow

// another makes the fake worker read a different receipt, so an upload isn't
// refused as a duplicate of the last one.
func another(w *world, amount float64) {
	res := *w.reader.res
	res.Amount = amount
	w.reader.res = &res
}

// useModelHub adds a model-hub provider and routes both tiers to it.
func useModelHub(t *testing.T, w *world) int64 {
	t.Helper()
	t.Setenv("OUTBOUND_ALLOW_HOSTS", "api.model-hub.svc.cluster.local")
	r := w.json("admin", "POST", "/api/admin/ai/providers",
		map[string]string{"name": "GPU", "kind": "model_hub", "api_key": fakeHubToken})
	if r.Code != 201 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	p := decode[ai.Provider](t, r)
	if p.BaseURL != ai.ModelHubURL || strings.Contains(r.Body.String(), "FAKE-MODEL-HUB") {
		t.Fatalf("a blank base URL means the in-cluster model-hub, and the token stays hidden: %s", r.Body)
	}
	r = w.json("admin", "PUT", "/api/admin/ai/routes/read_receipt", map[string]any{
		"policy": "fast_then_refine", "fast_provider_id": p.ID, "fast_model": "qwen3.5:9b", "fast_effort": "low",
		"strong_provider_id": p.ID, "strong_model": "qwen3.5:35b", "strong_effort": "high"})
	if r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	return p.ID
}

func TestModelHubProviderNeedsItsToken(t *testing.T) {
	w := newWorld(t)
	t.Setenv("OUTBOUND_ALLOW_HOSTS", "api.model-hub.svc.cluster.local")
	r := w.json("admin", "POST", "/api/admin/ai/providers", map[string]string{"name": "GPU", "kind": "model_hub"})
	if r.Code != 400 || !strings.Contains(r.Body.String(), "app token") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	pid := useModelHub(t, w)
	r = w.json("admin", "PATCH", "/api/admin/ai/providers/"+strconv.FormatInt(pid, 10), map[string]string{"api_key": ""})
	if r.Code != 400 {
		t.Fatalf("removing the token: %d %s", r.Code, r.Body)
	}
}

func TestModelHubPriorityFollowsWhoIsWaiting(t *testing.T) {
	w := newWorld(t)
	w.upload("owner", "cloud.png", []byte("cloud"))
	if got := w.reader.specs[len(w.reader.specs)-1]; got.Priority != "" {
		t.Fatalf("only model-hub readings carry a priority, got %q", got.Priority)
	}
	useModelHub(t, w)
	another(w, 20)
	if r := w.upload("owner", "a.png", []byte("1")); r.Code >= 300 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	up := w.reader.specs[len(w.reader.specs)-1]
	if up.Kind != ai.KindModelHub || up.Model != "qwen3.5:9b" || up.Effort != "low" || up.APIKey != fakeHubToken ||
		up.BaseURL != ai.ModelHubURL || up.Priority != ai.PriorityInteractive {
		t.Fatalf("upload: %+v", up)
	}
	w.runJobs()
	night := w.reader.specs[len(w.reader.specs)-1]
	if night.Model != "qwen3.5:35b" || night.Priority != ai.PriorityBulk {
		t.Fatalf("overnight: %+v", night)
	}
}

func TestBusyModelHubDefersTheNightAndExplainsAnUpload(t *testing.T) {
	w := newWorld(t)
	useModelHub(t, w)
	w.upload("owner", "a.png", []byte("1"))
	w.reader.err = &ocr.WorkerError{Class: "queue_busy", Status: 503}

	r := w.upload("owner", "b.png", []byte("2"))
	if r.Code != 503 || !strings.Contains(r.Body.String(), "busy") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}

	w.runJobs()
	var status, last, notBefore string
	var attempts int
	w.srv.Store.DB.QueryRow(`SELECT status, attempts, last_error, not_before FROM jobs`).Scan(&status, &attempts, &last, &notBefore)
	nb, _ := time.Parse(time.RFC3339Nano, notBefore)
	if status != "pending" || attempts != 0 || !strings.Contains(last, "busy") || time.Until(nb) < 29*time.Minute {
		t.Fatalf("%s %d %s %s", status, attempts, last, notBefore)
	}
	// Cloud spend limits don't apply to local models.
	w.reader.err = nil
	another(w, 30)
	w.ai.SetUserLimit(context.Background(), w.ids["owner"], 0)
	if r := w.upload("owner", "c.png", []byte("3")); r.Code >= 300 {
		t.Fatalf("a used-up cloud limit blocked a local reading: %d %s", r.Code, r.Body)
	}
}
