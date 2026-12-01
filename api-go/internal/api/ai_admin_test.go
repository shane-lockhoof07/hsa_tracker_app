package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"hsa-app/internal/ai"
	"hsa-app/internal/crypto"
	"hsa-app/internal/ocr"
)

func TestProvidersNeverShowTheirKey(t *testing.T) {
	w := newWorld(t)
	r := w.json("admin", "POST", "/api/admin/ai/providers",
		map[string]string{"name": "Second", "kind": "anthropic", "api_key": "sk-ant-api03-ANOTHER-FAKE-KEY-9876"}) // gitleaks:allow
	if r.Code != 201 || strings.Contains(r.Body.String(), "ANOTHER-FAKE") || !strings.Contains(r.Body.String(), `"key_last4":"9876"`) {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	list := w.do("admin", "GET", "/api/admin/ai/providers", nil, "").Body.String()
	if strings.Contains(list, "FAKE-TEST-KEY") || strings.Contains(list, "ANOTHER-FAKE") || strings.Contains(list, "ciphertext") {
		t.Fatalf("list leaks a key: %s", list)
	}
}

func TestProviderValidation(t *testing.T) {
	w := newWorld(t)
	bad := []map[string]string{
		{"name": "x", "kind": "gpt-4"},
		{"name": "", "kind": "anthropic", "api_key": "k"},
		{"name": "NoKey", "kind": "anthropic"},
		{"name": "NoURL", "kind": "openai_compatible"},
		{"name": "LAN", "kind": "openai_compatible", "base_url": "http://192.168.1.20:11434/v1"},
		{"name": "Creds", "kind": "openai_compatible", "base_url": "https://u:p@api.example.com"},
		{"name": "Anthropic", "kind": "anthropic", "api_key": "duplicate-name-key"},
	}
	for _, b := range bad {
		if r := w.json("admin", "POST", "/api/admin/ai/providers", b); r.Code != 400 {
			t.Errorf("%v: %d %s", b, r.Code, r.Body)
		}
	}
	// A keyless local OCR provider is fine.
	if r := w.json("admin", "POST", "/api/admin/ai/providers", map[string]string{"name": "OCR", "kind": "tesseract"}); r.Code != 201 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
}

func TestSavingKeysNeedsAMasterKey(t *testing.T) {
	w := newWorld(t)
	w.ai.Keys, _ = crypto.Parse("")
	r := w.json("admin", "POST", "/api/admin/ai/providers", map[string]string{"name": "B", "kind": "anthropic", "api_key": "sk-something-long"})
	if r.Code != 409 || !strings.Contains(r.Body.String(), "HSA_MASTER_KEYS") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
}

func TestRouteSettingsAndFallbackValidation(t *testing.T) {
	w := newWorld(t)
	pid := w.provider
	r := w.json("admin", "PUT", "/api/admin/ai/routes/read_receipt", map[string]any{
		"policy": "fast_then_refine", "fast_provider_id": pid, "strong_provider_id": pid,
		"strong_model": "claude-sonnet-5-5", "strong_fallback": "claude-opus-5-5"})
	if r.Code != 422 || !strings.Contains(r.Body.String(), "can only fall back to claude-sonnet-5") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	r = w.json("admin", "PUT", "/api/admin/ai/routes/read_receipt", map[string]any{
		"policy": "strong_only", "fast_provider_id": pid, "strong_provider_id": pid, "strong_effort": "max", "strong_fallback": "off"})
	if r.Code != 200 || strings.Contains(r.Body.String(), "FAKE-TEST-KEY") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	for _, b := range []map[string]any{{"policy": "sometimes"}, {"policy": "fast_only", "fast_effort": "extreme"}, {"policy": "fast_only", "fast_provider_id": 999}} {
		if r := w.json("admin", "PUT", "/api/admin/ai/routes/read_receipt", b); r.Code != 400 {
			t.Errorf("%v: %d", b, r.Code)
		}
	}
	// strong_only: uploads use the strong tier.
	w.upload("owner", "a.png", []byte("1"))
	if got := w.reader.specs[len(w.reader.specs)-1]; got.Model != "claude-sonnet-5-5" || got.Effort != "max" || got.Fallback != "off" || got.APIKey != fakeAnthropicKey {
		t.Fatalf("%+v", got)
	}
}

func TestTestingAProvider(t *testing.T) {
	w := newWorld(t)
	path := "/api/admin/ai/providers/" + strconv.FormatInt(w.provider, 10) + "/test"
	if r := w.json("admin", "POST", path, map[string]string{"model": "claude-haiku-5-5"}); !strings.Contains(r.Body.String(), `"ok":true`) {
		t.Fatalf("%s", r.Body)
	}
	w.reader.testErr = &ocr.WorkerError{Class: "auth"}
	if r := w.json("admin", "POST", path, map[string]string{"model": "claude-haiku-5-5"}); !strings.Contains(r.Body.String(), `"error_class":"auth"`) {
		t.Fatalf("%s", r.Body)
	}
}

func TestUploadsAreAccountedAndLimited(t *testing.T) {
	w := newWorld(t)
	w.upload("owner", "a.png", []byte("1"))
	var n, cost int64
	var tier, model string
	w.srv.Store.DB.QueryRow(`SELECT COUNT(*), SUM(cost_micros), MAX(tier), MAX(model) FROM ai_calls WHERE user_id = ? AND ok = 1`,
		w.ids["owner"]).Scan(&n, &cost, &tier, &model)
	if n != 1 || tier != "fast" || model != "claude-haiku-5-5" || cost != ai.CostMicros("anthropic", model, 1000, 200) {
		t.Fatalf("%d %d %s %s", n, cost, tier, model)
	}
	usage := decode[ai.Usage](t, w.do("owner", "GET", "/api/me/ai-usage", nil, ""))
	if usage.Calls != 1 || usage.LimitUSD != 5 {
		t.Fatalf("%+v", usage)
	}
	// Spend the limit, and the next upload is refused before any call.
	w.ai.SetUserLimit(context.Background(), w.ids["owner"], 0)
	calls := len(w.reader.specs)
	if r := w.upload("owner", "b.png", []byte("2")); r.Code != http.StatusTooManyRequests || len(w.reader.specs) != calls {
		t.Fatalf("%d", r.Code)
	}
	// A failed call is recorded too, with its category.
	w.reader.err = &ocr.WorkerError{Class: "rate_limited"}
	w.upload("contributor", "c.png", []byte("3"))
	var class string
	w.srv.Store.DB.QueryRow(`SELECT error_class FROM ai_calls WHERE ok = 0`).Scan(&class)
	if class != "rate_limited" {
		t.Fatal(class)
	}
}

func TestReadingErrorsTellThePersonWhatToDo(t *testing.T) {
	w := newWorld(t)
	w.reader.err = &ocr.WorkerError{Class: "refused"}
	if r := w.upload("owner", "a.png", []byte("1")); r.Code != 422 {
		t.Fatalf("refused: %d", r.Code)
	}
	w.reader.err = &ocr.WorkerError{Class: "bad_upload"}
	if r := w.upload("owner", "a.png", []byte("2")); r.Code != 400 {
		t.Fatalf("bad upload: %d", r.Code)
	}
	w.reader.err = nil
	w.srv.Store.DB.Exec(`DELETE FROM ai_routes`)
	w.srv.Store.DB.Exec(`DELETE FROM ai_providers`)
	t.Setenv("ANTHROPIC_API_KEY", "")
	if r := w.upload("owner", "a.png", []byte("3")); r.Code != http.StatusServiceUnavailable || !strings.Contains(r.Body.String(), "Administration") {
		t.Fatalf("not configured: %d %s", r.Code, r.Body)
	}
	if fs := w.files(); len(fs) != 0 {
		t.Fatalf("failed readings leave no files: %v", fs)
	}
}

func TestLimitsAdmin(t *testing.T) {
	w := newWorld(t)
	if r := w.json("admin", "PUT", "/api/admin/ai/limits/default", map[string]any{"usd": 12.5}); r.Code != 200 || !strings.Contains(r.Body.String(), `"default_usd":12.5`) {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if r := w.json("admin", "PUT", "/api/admin/ai/limits/default", map[string]any{"usd": -1}); r.Code != 400 {
		t.Fatal(r.Code)
	}
	if r := w.json("admin", "PUT", "/api/admin/ai/limits/users/"+w.ids["viewer"], map[string]any{"usd": 1}); r.Code != 200 {
		t.Fatal(r.Code)
	}
	if u := decode[ai.Usage](t, w.do("viewer", "GET", "/api/me/ai-usage", nil, "")); u.LimitUSD != 1 || !u.OwnLimit {
		t.Fatalf("%+v", u)
	}
}
