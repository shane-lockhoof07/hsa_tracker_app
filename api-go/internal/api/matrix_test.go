package api

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

// fill turns a route pattern into a real path in w.
func (w *world) fill(pattern, receiptID string) string {
	p := strings.ReplaceAll(pattern, "{aid}", fmt.Sprint(w.account))
	p = strings.ReplaceAll(p, "{id}", receiptID)
	p = strings.ReplaceAll(p, "{pid}", fmt.Sprint(w.provider))
	p = strings.ReplaceAll(p, "{route}", "read_receipt")
	return strings.ReplaceAll(p, "{uid}", w.ids["contributor"])
}

var personas = []string{"", "owner", "contributor", "viewer", "stranger", "admin"}

// expect is the status class a persona must get under a policy:
// "ok" (anything but 401/403/404), or that exact code.
func expect(p Policy, who string) string {
	if p == Public {
		return "ok"
	}
	if who == "" {
		return "401"
	}
	switch p {
	case User:
		return "ok"
	case Admin:
		if who == "admin" {
			return "ok"
		}
		return "403"
	}
	// Account and receipt policies: outsiders (including a global admin who
	// isn't a member) must not learn the account exists.
	if who == "stranger" || who == "admin" {
		return "404"
	}
	rank := map[string]int{"viewer": 1, "contributor": 2, "owner": 3}[who]
	need := map[Policy]int{AccountRead: 1, ReceiptRead: 1, AccountWrite: 2, ReceiptWrite: 2, AccountOwner: 3}[p]
	if rank >= need {
		return "ok"
	}
	return "403"
}

func TestEveryRouteDeclaresAPolicy(t *testing.T) {
	seen := map[string]bool{}
	for _, rt := range (&Server{}).Routes() {
		key := rt.Method + " " + rt.Pattern
		if rt.Policy < Public || rt.Policy > ReceiptWrite || rt.h == nil {
			t.Errorf("%s: missing policy or handler", key)
		}
		if seen[key] {
			t.Errorf("%s declared twice", key)
		}
		seen[key] = true
	}
	if len(seen) < 25 {
		t.Fatalf("only %d routes?", len(seen))
	}
}

// TestAccessMatrix calls every route as every persona, each in a fresh world
// so a destructive call can't change what the next one sees.
func TestAccessMatrix(t *testing.T) {
	for _, rt := range (&Server{}).Routes() {
		for _, who := range personas {
			rt, who := rt, who
			name := fmt.Sprintf("%s %s as %q", rt.Method, rt.Pattern, who)
			t.Run(name, func(t *testing.T) {
				w := newWorld(t)
				rid := w.newReceipt("matrix")
				r := w.do(who, rt.Method, w.fill(rt.Pattern, rid), bytes.NewReader([]byte("{}")), "application/json")
				want := expect(rt.Policy, who)
				got := fmt.Sprint(r.Code)
				if want == "ok" {
					if got == "401" || got == "403" || got == "404" {
						t.Fatalf("policy %s: %s got %d %s", rt.Policy, who, r.Code, r.Body)
					}
				} else if got != want {
					t.Fatalf("policy %s: want %s, got %d %s", rt.Policy, want, r.Code, r.Body)
				}
			})
		}
	}
}

func TestStateChangesNeedTheCSRFHeader(t *testing.T) {
	w := newWorld(t)
	rid := w.newReceipt("csrf")
	for _, rt := range w.srv.Routes() {
		if rt.Method == "GET" {
			continue
		}
		req := httptest.NewRequest(rt.Method, w.fill(rt.Pattern, rid), bytes.NewReader([]byte("{}")))
		req.Header.Set("Content-Type", "application/json")
		// The CSRF check runs before anything else, so one signed-in
		// user covers every route.
		req.AddCookie(cookie(w.tokens["owner"]))
		rec := httptest.NewRecorder()
		w.h.ServeHTTP(rec, req)
		if rec.Code != 403 || !strings.Contains(rec.Body.String(), CSRFHeader) {
			t.Errorf("%s %s without %s: %d", rt.Method, rt.Pattern, CSRFHeader, rec.Code)
		}
	}
}
