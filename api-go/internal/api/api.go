// Package api is the HTTP interface.
//
// Every route is declared in Routes with an access Policy, and one wrapper
// (guard) enforces it: handlers never decide who may call them. The access
// matrix test walks the same table, so a route without the right policy fails
// the build.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"time"

	"hsa-app/internal/ai"
	"hsa-app/internal/audit"
	"hsa-app/internal/auth"
	"hsa-app/internal/files"
	"hsa-app/internal/jobs"
	"hsa-app/internal/ocr"
	"hsa-app/internal/store"
	"hsa-app/internal/updater"
	"hsa-app/internal/users"
)

// Policy says who may call a route.
type Policy int

const (
	Public       Policy = iota + 1 // anyone
	User                           // any signed-in user
	Admin                          // global admin
	AccountRead                    // member of {aid}, any role
	AccountWrite                   // contributor or owner of {aid}
	AccountOwner                   // owner of {aid}
	ReceiptRead                    // member of the account receipt {id} belongs to
	ReceiptWrite                   // contributor or owner of that account
)

func (p Policy) String() string {
	return [...]string{"", "public", "user", "admin", "account-read", "account-write", "account-owner",
		"receipt-read", "receipt-write"}[p]
}

// CSRFHeader must accompany every state-changing request. A cross-site form
// can't set it, and a cross-site fetch that does needs a CORS preflight,
// which this API never grants.
const CSRFHeader, CSRFValue = "X-Requested-With", "hsa"

type Server struct {
	Store    store.Store
	Users    users.Store
	Sessions *auth.Sessions
	Audit    audit.Log
	Files    files.Store
	AI       *ai.Store
	Reader   ReceiptReader // the ocr.Runner
	Worker   ocr.Worker    // for "test this provider"
	Previews Previewer     // nil: previews are the original files
	Jobs     *jobs.Queue
	Updates  *updater.Service
	Log      *slog.Logger
	Now      func() time.Time
	// ForwardedHops: trusted proxies in front of the API (see auth.ClientIP).
	ForwardedHops int
	LoginByIP     *auth.Window // all attempts per client address
	LoginByUser   *auth.Window // failed attempts per username

	// Demo mode: synthetic data, canned AI, some routes refused, per-address
	// request budgets.
	Demo         bool
	DemoAccounts any          // what /api/demo publishes
	DemoAll      *auth.Window // all requests per address
	DemoWrites   *auth.Window // state-changing requests per address
}

// demoBlocked: routes that would let one visitor lock others out, reach
// outside, or change how the demo works.
var demoBlocked = map[string]bool{
	"POST /api/auth/password":                    true,
	"POST /api/auth/logout-everywhere":           true,
	"POST /api/accounts":                         true,
	"PATCH /api/accounts/{aid}":                  true,
	"POST /api/accounts/{aid}/members":           true,
	"PUT /api/accounts/{aid}/members/{uid}":      true,
	"DELETE /api/accounts/{aid}/members/{uid}":   true,
	"POST /api/accounts/{aid}/leave":             true,
	"POST /api/admin/users":                      true,
	"PATCH /api/admin/users/{uid}":               true,
	"POST /api/admin/users/{uid}/password":       true,
	"POST /api/admin/update":                     true,
	"POST /api/admin/ai/providers":               true,
	"PATCH /api/admin/ai/providers/{pid}":        true,
	"DELETE /api/admin/ai/providers/{pid}":       true,
	"POST /api/admin/ai/providers/{pid}/test":    true,
	"PUT /api/admin/ai/routes/{route}":           true,
	"PUT /api/admin/ai/limits/default":           true,
	"PUT /api/admin/ai/limits/users/{uid}":       true,
	"PUT /api/admin/jobs/schedule":               true,
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ReceiptReader reads a receipt with one tier of an AI route.
type ReceiptReader interface {
	Read(ctx context.Context, who ocr.Who, route, tier, filename string, data []byte) (*ocr.Reading, error)
}

// Previewer makes a small JPEG of a receipt photo (the worker does).
type Previewer interface {
	Preview(ctx context.Context, photo io.Reader, size int64) ([]byte, error)
}

// req is what the guard hands a handler.
type req struct {
	User    *users.User
	Account int64          // from {aid}, or the receipt's account
	Role    string         // the user's role in that account
	Receipt *store.Receipt // loaded for Receipt* routes
	IP      string
	Token   string
}

type handler func(http.ResponseWriter, *http.Request, *req)

// Route is one entry of the API.
type Route struct {
	Method, Pattern string
	Policy          Policy
	h               handler
}

// Routes is the whole API, with each route's policy.
func (s *Server) Routes() []Route {
	return []Route{
		{"GET", "/api/health", Public, s.health},
		{"GET", "/api/demo", Public, s.demoInfo},
		{"POST", "/api/auth/login", Public, s.login},
		{"POST", "/api/auth/logout", User, s.logout},
		{"GET", "/api/auth/me", User, s.me},
		{"POST", "/api/auth/password", User, s.changePassword},
		{"POST", "/api/auth/logout-everywhere", User, s.logoutEverywhere},

		{"GET", "/api/accounts", User, s.listAccounts},
		{"POST", "/api/accounts", User, s.createAccount},
		{"GET", "/api/accounts/{aid}", AccountRead, s.getAccount},
		{"PATCH", "/api/accounts/{aid}", AccountOwner, s.renameAccount},
		{"GET", "/api/accounts/{aid}/members", AccountRead, s.listMembers},
		{"POST", "/api/accounts/{aid}/members", AccountOwner, s.addMember},
		{"PUT", "/api/accounts/{aid}/members/{uid}", AccountOwner, s.setMemberRole},
		{"DELETE", "/api/accounts/{aid}/members/{uid}", AccountOwner, s.removeMember},
		{"POST", "/api/accounts/{aid}/leave", AccountRead, s.leaveAccount},

		{"GET", "/api/accounts/{aid}/receipts", AccountRead, s.listReceipts},
		{"GET", "/api/accounts/{aid}/receipts/deleted", AccountRead, s.listDeleted},
		{"POST", "/api/accounts/{aid}/receipts", AccountWrite, s.upload},
		{"POST", "/api/accounts/{aid}/deduct", AccountWrite, s.deduct},

		{"GET", "/api/receipts/{id}", ReceiptRead, s.getReceipt},
		{"GET", "/api/receipts/{id}/file", ReceiptRead, s.file},
		{"GET", "/api/receipts/{id}/preview", ReceiptRead, s.preview},
		{"PUT", "/api/receipts/{id}", ReceiptWrite, s.update},
		{"DELETE", "/api/receipts/{id}", ReceiptWrite, s.remove},
		{"POST", "/api/receipts/{id}/restore", ReceiptWrite, s.restore},
		{"GET", "/api/receipts/{id}/extractions", ReceiptRead, s.extractions},
		{"POST", "/api/receipts/{id}/confirm", ReceiptWrite, s.confirm},
		{"POST", "/api/receipts/{id}/suggestion", ReceiptWrite, s.suggestion},
		{"PUT", "/api/receipts/{id}/items", ReceiptWrite, s.labelItems},

		{"GET", "/api/admin/users", Admin, s.adminListUsers},
		{"POST", "/api/admin/users", Admin, s.adminCreateUser},
		{"PATCH", "/api/admin/users/{uid}", Admin, s.adminUpdateUser},
		{"POST", "/api/admin/users/{uid}/password", Admin, s.adminResetPassword},
		{"GET", "/api/admin/audit", Admin, s.adminAudit},
		{"GET", "/api/admin/update", Admin, s.updateStatus},
		{"POST", "/api/admin/update", Admin, s.updateStart},

		{"GET", "/api/admin/ai/providers", Admin, s.aiListProviders},
		{"POST", "/api/admin/ai/providers", Admin, s.aiCreateProvider},
		{"PATCH", "/api/admin/ai/providers/{pid}", Admin, s.aiUpdateProvider},
		{"DELETE", "/api/admin/ai/providers/{pid}", Admin, s.aiDeleteProvider},
		{"POST", "/api/admin/ai/providers/{pid}/test", Admin, s.aiTestProvider},
		{"GET", "/api/admin/ai/routes", Admin, s.aiListRoutes},
		{"PUT", "/api/admin/ai/routes/{route}", Admin, s.aiSaveRoute},
		{"GET", "/api/admin/ai/limits", Admin, s.aiLimits},
		{"PUT", "/api/admin/ai/limits/default", Admin, s.aiSetDefaultLimit},
		{"PUT", "/api/admin/ai/limits/users/{uid}", Admin, s.aiSetUserLimit},
		{"GET", "/api/me/ai-usage", User, s.myUsage},
		{"GET", "/api/admin/jobs", Admin, s.adminJobs},
		{"PUT", "/api/admin/jobs/schedule", Admin, s.adminSetSchedule},
		{"POST", "/api/admin/jobs/run-now", Admin, s.adminRunNow},
	}
}

// Handler builds the mux: every route through the guard, plus headers.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		mux.Handle(rt.Method+" "+rt.Pattern, s.guard(rt))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "Not found"})
	})
	return s.headers(mux)
}

func (s *Server) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		defer func() {
			if p := recover(); p != nil {
				s.Log.Error("panic", "panic", p, "stack", string(debug.Stack()))
				writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "Something went wrong"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func notFound(w http.ResponseWriter, what string) {
	writeJSON(w, http.StatusNotFound, map[string]string{"error": what + " not found"})
}

func (s *Server) guard(rt Route) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rq := &req{IP: auth.ClientIP(r, s.ForwardedHops)}
		if s.Demo {
			if demoBlocked[rt.Method+" "+rt.Pattern] {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Not available in the demo"})
				return
			}
			win := s.DemoAll
			if r.Method != http.MethodGet {
				if wait := s.DemoWrites.RetryAfter(rq.IP); wait > 0 {
					w.Header().Set("Retry-After", strconv.Itoa(wait))
					writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Slow down a little (demo limit)"})
					return
				}
				s.DemoWrites.Hit(rq.IP)
			}
			if wait := win.RetryAfter(rq.IP); wait > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(wait))
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Slow down a little (demo limit)"})
				return
			}
			win.Hit(rq.IP)
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(CSRFHeader) != CSRFValue {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "Missing " + CSRFHeader + " header"})
			return
		}
		if rt.Policy == Public {
			rt.h(w, r, rq)
			return
		}
		ctx := r.Context()
		if c, err := r.Cookie(auth.CookieName); err == nil {
			rq.Token = c.Value
		}
		uid, ok, err := s.Sessions.Lookup(ctx, rq.Token)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "", err)
			return
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Sign in first"})
			return
		}
		u, err := s.Users.Get(ctx, uid)
		if err != nil || !u.Active {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Sign in first"})
			return
		}
		rq.User = &u

		need := 0
		what := "Account"
		switch rt.Policy {
		case User:
		case Admin:
			if !u.IsAdmin() {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Administrators only"})
				return
			}
		case AccountRead, AccountWrite, AccountOwner:
			aid, err := strconv.ParseInt(r.PathValue("aid"), 10, 64)
			if err != nil {
				notFound(w, what)
				return
			}
			rq.Account = aid
			need = map[Policy]int{AccountRead: 1, AccountWrite: 2, AccountOwner: 3}[rt.Policy]
		case ReceiptRead, ReceiptWrite:
			what = "Receipt"
			id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
			if err != nil {
				notFound(w, what)
				return
			}
			rec, err := s.Store.Get(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				notFound(w, what)
				return
			} else if err != nil {
				s.fail(w, http.StatusInternalServerError, "", err)
				return
			}
			rq.Receipt, rq.Account = &rec, rec.AccountID
			need = map[Policy]int{ReceiptRead: 1, ReceiptWrite: 2}[rt.Policy]
		default:
			s.fail(w, http.StatusInternalServerError, "", errors.New("route without a policy: "+rt.Pattern))
			return
		}
		if need > 0 {
			role, err := s.Users.MemberRole(ctx, rq.Account, u.ID)
			if err != nil {
				s.fail(w, http.StatusInternalServerError, "", err)
				return
			}
			if role == "" {
				// Not a member: as far as this user can tell, it doesn't
				// exist. A 403 would confirm that it does.
				notFound(w, what)
				return
			}
			if users.Rank(role) < need {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "Your role in this account doesn't allow that"})
				return
			}
			rq.Role = role
		}
		rt.h(w, r, rq)
	})
}

// ---------------------------------------------------------------- helpers --

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fail logs err and answers with msg; a 500 never echoes internal detail.
func (s *Server) fail(w http.ResponseWriter, status int, msg string, err error) {
	if err != nil {
		s.Log.Error("request failed", "status", status, "msg", msg, "err", err)
	}
	if status == http.StatusInternalServerError || msg == "" {
		msg = "Something went wrong"
	}
	writeJSON(w, status, map[string]string{"error": msg})
}

func readJSON(r *http.Request, v any) bool {
	return json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(v) == nil
}

func (s *Server) audit(ctx context.Context, rq *req, action, ttype, tid string, detail map[string]any) {
	actor := ""
	if rq.User != nil {
		actor = rq.User.ID
	}
	if err := audit.Record(ctx, s.Audit.DB, actor, action, ttype, tid, rq.IP, detail); err != nil {
		s.Log.Error("audit write failed", "action", action, "err", err)
	}
}

func (s *Server) health(w http.ResponseWriter, r *http.Request, _ *req) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "healthy"})
}

func (s *Server) demoInfo(w http.ResponseWriter, r *http.Request, _ *req) {
	if !s.Demo {
		writeJSON(w, http.StatusOK, map[string]any{"enabled": false})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"enabled": true, "accounts": s.DemoAccounts, "resets_at_utc": "04:00"})
}
