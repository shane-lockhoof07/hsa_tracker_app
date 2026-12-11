// Package ai decides which provider and model answer each AI task, keeps the
// keys (encrypted), enforces spend limits and records every call.
//
// Call sites name a route ("read_receipt") and a tier ("fast" or "strong"),
// never a model. Settings come from the database (set in the admin UI), else
// the environment (ANTHROPIC_API_KEY), else built-in defaults.
package ai

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"hsa-app/internal/crypto"
	"hsa-app/internal/netguard"
)

const (
	KindAnthropic = "anthropic"
	KindOpenAI    = "openai_compatible"
	KindTesseract = "tesseract"
	// KindModelHub is the home GPU queue (model-hub): local models, run one
	// at a time, through its OpenAI-compatible endpoint. The key is the app
	// token from `model-hub client-add hsa --role app`.
	KindModelHub = "model_hub"

	// ModelHubURL is model-hub inside the cluster, used when a model_hub
	// provider is saved without a base URL.
	ModelHubURL = "http://api.model-hub.svc.cluster.local:8080"

	// Queue priorities for model-hub: a person is waiting, or not.
	PriorityInteractive = "interactive"
	PriorityBulk        = "bulk"

	FastThenRefine = "fast_then_refine"
	StrongOnly     = "strong_only"
	FastOnly       = "fast_only"

	Fast   = "fast"
	Strong = "strong"

	ReadReceipt = "read_receipt"
)

// DefaultMonthlyCents is the per-user limit when none is set ($5).
const DefaultMonthlyCents = 500

// TierDefaults is a route's built-in model choice for one tier.
type TierDefaults struct{ Model, Effort string }

// RouteDefaults describes an AI task.
type RouteDefaults struct {
	Policy      string
	Fast        TierDefaults
	Strong      TierDefaults
	Description string
}

var Routes = map[string]RouteDefaults{
	ReadReceipt: {
		Policy:      FastThenRefine,
		Fast:        TierDefaults{"claude-haiku-5-5", "low"},
		Strong:      TierDefaults{"claude-sonnet-5-5", "high"},
		Description: "Read a receipt and classify its line items (vision).",
	},
}

func ValidPolicy(p string) bool { return p == FastThenRefine || p == StrongOnly || p == FastOnly }
func ValidKind(k string) bool {
	return k == KindAnthropic || k == KindOpenAI || k == KindTesseract || k == KindModelHub
}

// NeedsKey: providers that refuse to work without a key (or token).
func NeedsKey(k string) bool { return k == KindAnthropic || k == KindModelHub }
func ValidEffort(e string) bool {
	return e == "" || e == "low" || e == "medium" || e == "high" || e == "xhigh" || e == "max"
}

// Models that take Anthropic's server-side refusal fallback.
var FallbackModels = map[string]bool{
	"claude-fable-5-2": true, "claude-fable-5-1": true, "claude-opus-5-5": true,
	"claude-opus-5": true, "claude-sonnet-5-5": true,
}

// A named fallback must be one the API accepts for that model.
var fallbackOnly = map[string]map[string]bool{"claude-sonnet-5-5": {"claude-sonnet-5": true}}

// FallbackProblem says why a model/fallback pair is invalid, or "".
func FallbackProblem(kind, model, fallback string) string {
	if fallback == "" || fallback == "default" || fallback == "off" {
		return ""
	}
	if kind != KindAnthropic || !FallbackModels[model] {
		return model + " has no refusal fallback; choose Automatic or Off"
	}
	if allowed, ok := fallbackOnly[model]; ok && !allowed[fallback] {
		var names []string
		for n := range allowed {
			names = append(names, n)
		}
		return model + " can only fall back to " + strings.Join(names, ", ")
	}
	if fallback == model {
		return "a model cannot fall back to itself"
	}
	return ""
}

// Provider is a configured endpoint. The key is never sent to the browser.
type Provider struct {
	ID        int64     `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	BaseURL   string    `json:"base_url"`
	HasKey    bool      `json:"has_key"`
	KeyLast4  string    `json:"key_last4"`
	UpdatedAt time.Time `json:"updated_at"`
	sealed    string
}

func keyContext(id int64) string { return "ai_provider:" + strconv.FormatInt(id, 10) + ":api_key" }

// Route is one task's stored settings ("" = use the default).
type Route struct {
	Route          string `json:"route"`
	Policy         string `json:"policy"`
	FastProvider   *int64 `json:"fast_provider_id"`
	FastModel      string `json:"fast_model"`
	FastEffort     string `json:"fast_effort"`
	FastFallback   string `json:"fast_fallback"`
	StrongProvider *int64 `json:"strong_provider_id"`
	StrongModel    string `json:"strong_model"`
	StrongEffort   string `json:"strong_effort"`
	StrongFallback string `json:"strong_fallback"`
}

// Spec is everything the worker needs for one call, key included. It only
// ever travels API -> worker inside the cluster.
type Spec struct {
	Kind     string `json:"kind"`
	BaseURL  string `json:"base_url,omitempty"`
	APIKey   string `json:"api_key,omitempty"`
	Model    string `json:"model"`
	Effort   string `json:"effort,omitempty"`
	Fallback string `json:"fallback,omitempty"`
	// Priority is model-hub's queue priority (interactive | bulk); the
	// runner sets it from whether a person is waiting.
	Priority string `json:"priority,omitempty"`
	// Not sent:
	ProviderID   *int64 `json:"-"`
	ProviderName string `json:"-"`
	Source       string `json:"-"` // database | environment | default
}

var (
	ErrNotConfigured = errors.New("no AI provider is configured for this task; add one in Administration › AI")
	ErrOverLimit     = errors.New("this month's AI limit is used up")
)

type Store struct {
	DB   *sql.DB
	Keys *crypto.Keyring
	Now  func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// ----------------------------------------------------------- providers --

func (s *Store) Providers(ctx context.Context) ([]Provider, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id, name, kind, COALESCE(base_url, ''),
		COALESCE(api_key_ciphertext, ''), COALESCE(key_last4, ''), updated_at FROM ai_providers ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Provider{}
	for rows.Next() {
		var p Provider
		var upd string
		if err := rows.Scan(&p.ID, &p.Name, &p.Kind, &p.BaseURL, &p.sealed, &p.KeyLast4, &upd); err != nil {
			return nil, err
		}
		p.HasKey = p.sealed != ""
		p.UpdatedAt, _ = time.Parse(time.RFC3339Nano, upd)
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) Provider(ctx context.Context, id int64) (Provider, error) {
	ps, err := s.Providers(ctx)
	if err != nil {
		return Provider{}, err
	}
	for _, p := range ps {
		if p.ID == id {
			return p, nil
		}
	}
	return Provider{}, sql.ErrNoRows
}

// ProviderInput is a create or update. APIKey nil = leave as is; "" = remove.
type ProviderInput struct {
	Name    string
	Kind    string
	BaseURL string
	APIKey  *string
}

// CheckBaseURL validates a provider URL (the outbound guard).
func CheckBaseURL(ctx context.Context, kind, raw string) (string, error) {
	if kind == KindTesseract {
		return "", nil
	}
	if raw == "" && kind == KindModelHub {
		raw = ModelHubURL
	}
	if raw == "" {
		if kind == KindOpenAI {
			return "", errors.New("an OpenAI-compatible provider needs a base URL")
		}
		return "", nil // Anthropic's own endpoint
	}
	return netguard.Check(ctx, raw)
}

// SaveProvider creates (id == 0) or updates a provider.
func (s *Store) SaveProvider(ctx context.Context, id int64, in ProviderInput, by string) (int64, error) {
	now := ts(s.now())
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if id == 0 {
		res, err := tx.ExecContext(ctx, `INSERT INTO ai_providers (name, kind, base_url, created_by, created_at, updated_at)
			VALUES (?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?)`, in.Name, in.Kind, in.BaseURL, by, now, now)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return 0, errors.New("a provider with that name exists")
			}
			return 0, err
		}
		id, _ = res.LastInsertId()
	} else if _, err := tx.ExecContext(ctx, `UPDATE ai_providers SET name = ?, base_url = NULLIF(?, ''), updated_at = ?
		WHERE id = ?`, in.Name, in.BaseURL, now, id); err != nil {
		return 0, err
	}
	if in.APIKey != nil {
		var sealed, last4 any
		if *in.APIKey != "" {
			c, err := s.Keys.Seal(keyContext(id), *in.APIKey)
			if err != nil {
				return 0, err
			}
			sealed, last4 = c, crypto.Last4(*in.APIKey)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE ai_providers SET api_key_ciphertext = ?, key_last4 = ? WHERE id = ?`,
			sealed, last4, id); err != nil {
			return 0, err
		}
	}
	return id, tx.Commit()
}

func (s *Store) DeleteProvider(ctx context.Context, id int64) error {
	res, err := s.DB.ExecContext(ctx, `DELETE FROM ai_providers WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (s *Store) providerKey(p Provider) (string, error) {
	if p.sealed == "" {
		return "", nil
	}
	return s.Keys.Open(keyContext(p.ID), p.sealed)
}

// --------------------------------------------------------------- routes --

func (s *Store) StoredRoute(ctx context.Context, name string) (*Route, error) {
	var r Route
	var fp, sp sql.NullInt64
	var ff, sf, fm, sm, fe, se sql.NullString
	err := s.DB.QueryRowContext(ctx, `SELECT route, policy, fast_provider_id, fast_model, fast_effort, fast_fallback,
		strong_provider_id, strong_model, strong_effort, strong_fallback FROM ai_routes WHERE route = ?`, name).Scan(
		&r.Route, &r.Policy, &fp, &fm, &fe, &ff, &sp, &sm, &se, &sf)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fp.Valid {
		r.FastProvider = &fp.Int64
	}
	if sp.Valid {
		r.StrongProvider = &sp.Int64
	}
	r.FastModel, r.FastEffort, r.FastFallback = fm.String, fe.String, ff.String
	r.StrongModel, r.StrongEffort, r.StrongFallback = sm.String, se.String, sf.String
	return &r, nil
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Store) SaveRoute(ctx context.Context, r Route, by string) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO ai_routes (route, policy, fast_provider_id, fast_model, fast_effort,
		fast_fallback, strong_provider_id, strong_model, strong_effort, strong_fallback, updated_by, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?)
		ON CONFLICT(route) DO UPDATE SET policy = excluded.policy,
		fast_provider_id = excluded.fast_provider_id, fast_model = excluded.fast_model,
		fast_effort = excluded.fast_effort, fast_fallback = excluded.fast_fallback,
		strong_provider_id = excluded.strong_provider_id, strong_model = excluded.strong_model,
		strong_effort = excluded.strong_effort, strong_fallback = excluded.strong_fallback,
		updated_by = excluded.updated_by, updated_at = excluded.updated_at`,
		r.Route, r.Policy, r.FastProvider, nullable(r.FastModel), nullable(r.FastEffort), nullable(r.FastFallback),
		r.StrongProvider, nullable(r.StrongModel), nullable(r.StrongEffort), nullable(r.StrongFallback), by, ts(s.now()))
	return err
}

// Policy is the route's effective policy.
func (s *Store) Policy(ctx context.Context, route string) (string, error) {
	r, err := s.StoredRoute(ctx, route)
	if err != nil {
		return "", err
	}
	if r != nil && r.Policy != "" {
		return r.Policy, nil
	}
	return Routes[route].Policy, nil
}

// Resolve picks the provider, model, effort and fallback for a route's tier,
// key included. Precedence: database > environment > defaults.
func (s *Store) Resolve(ctx context.Context, route, tier string) (Spec, error) {
	def, ok := Routes[route]
	if !ok {
		return Spec{}, fmt.Errorf("unknown AI route %q", route)
	}
	td := def.Fast
	if tier == Strong {
		td = def.Strong
	}
	stored, err := s.StoredRoute(ctx, route)
	if err != nil {
		return Spec{}, err
	}
	var pid *int64
	model, effort, fallback := td.Model, td.Effort, ""
	if stored != nil {
		if tier == Fast {
			pid = stored.FastProvider
			model, effort, fallback = or(stored.FastModel, model), or(stored.FastEffort, effort), stored.FastFallback
		} else {
			pid = stored.StrongProvider
			model, effort, fallback = or(stored.StrongModel, model), or(stored.StrongEffort, effort), stored.StrongFallback
		}
	}
	if pid != nil {
		p, err := s.Provider(ctx, *pid)
		if err != nil {
			return Spec{}, ErrNotConfigured
		}
		key, err := s.providerKey(p)
		if err != nil {
			return Spec{}, fmt.Errorf("provider %s: %w", p.Name, err)
		}
		if NeedsKey(p.Kind) && key == "" {
			return Spec{}, fmt.Errorf("provider %s has no key", p.Name)
		}
		return Spec{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: key, Model: model, Effort: effort, Fallback: fallback,
			ProviderID: &p.ID, ProviderName: p.Name, Source: "database"}, nil
	}
	if key := os.Getenv("ANTHROPIC_API_KEY"); key != "" {
		// Environment configuration: ANTHROPIC_MODEL, if set, is the strong model.
		if m := os.Getenv("ANTHROPIC_MODEL"); m != "" && tier == Strong && (stored == nil || stored.StrongModel == "") {
			model = m
		}
		return Spec{Kind: KindAnthropic, APIKey: key, Model: model, Effort: effort, Fallback: fallback,
			ProviderName: "Anthropic (environment)", Source: "environment"}, nil
	}
	return Spec{}, ErrNotConfigured
}

func or(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

// --------------------------------------------------------------- limits --

func (s *Store) monthStart() string {
	n := s.now()
	return ts(time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, time.UTC))
}

// SpentMicros is what the user's calls cost this calendar month (UTC).
func (s *Store) SpentMicros(ctx context.Context, userID string) (int64, error) {
	var v sql.NullInt64
	err := s.DB.QueryRowContext(ctx, `SELECT SUM(cost_micros) FROM ai_calls WHERE user_id = ? AND at >= ?`,
		userID, s.monthStart()).Scan(&v)
	return v.Int64, err
}

func (s *Store) DefaultLimitCents(ctx context.Context) (int64, error) {
	var v string
	err := s.DB.QueryRowContext(ctx, `SELECT value FROM app_settings WHERE key = 'default_monthly_cents'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultMonthlyCents, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

func (s *Store) SetDefaultLimitCents(ctx context.Context, c int64) error {
	_, err := s.DB.ExecContext(ctx, `INSERT INTO app_settings (key, value) VALUES ('default_monthly_cents', ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, strconv.FormatInt(c, 10))
	return err
}

// LimitCents is the user's own limit, else the default.
func (s *Store) LimitCents(ctx context.Context, userID string) (int64, bool, error) {
	var c int64
	err := s.DB.QueryRowContext(ctx, `SELECT monthly_cents FROM user_limits WHERE user_id = ?`, userID).Scan(&c)
	if errors.Is(err, sql.ErrNoRows) {
		d, err := s.DefaultLimitCents(ctx)
		return d, false, err
	}
	return c, true, err
}

// SetUserLimit sets (cents >= 0) or clears (cents < 0) a user's own limit.
func (s *Store) SetUserLimit(ctx context.Context, userID string, cents int64) error {
	if cents < 0 {
		_, err := s.DB.ExecContext(ctx, `DELETE FROM user_limits WHERE user_id = ?`, userID)
		return err
	}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO user_limits (user_id, monthly_cents) VALUES (?, ?)
		ON CONFLICT(user_id) DO UPDATE SET monthly_cents = excluded.monthly_cents`, userID, cents)
	return err
}

// CheckSpend refuses once the user has spent their monthly limit.
func (s *Store) CheckSpend(ctx context.Context, userID string) error {
	limit, _, err := s.LimitCents(ctx, userID)
	if err != nil {
		return err
	}
	spent, err := s.SpentMicros(ctx, userID)
	if err != nil {
		return err
	}
	if spent >= limit*10_000 { // cents -> micro-dollars
		return ErrOverLimit
	}
	return nil
}

// ---------------------------------------------------------------- calls --

// Call is one recorded model call.
type Call struct {
	UserID, Route, Tier, Kind, Model, ErrorClass string
	AccountID, ReceiptID, JobID                  *int64
	ProviderID                                   *int64
	OK                                           bool
	InputTokens, OutputTokens                    int
	LatencyMS                                    int64
}

func (s *Store) Record(ctx context.Context, c Call) (int64, error) {
	cost := CostMicros(c.Kind, c.Model, c.InputTokens, c.OutputTokens)
	_, err := s.DB.ExecContext(ctx, `INSERT INTO ai_calls (at, user_id, account_id, route, tier, provider_id,
		provider_kind, model, receipt_id, job_id, ok, error_class, input_tokens, output_tokens, cost_micros, latency_ms)
		VALUES (?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?)`,
		ts(s.now()), c.UserID, c.AccountID, c.Route, c.Tier, c.ProviderID, c.Kind, c.Model, c.ReceiptID, c.JobID,
		b2i(c.OK), c.ErrorClass, c.InputTokens, c.OutputTokens, cost, c.LatencyMS)
	return cost, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// Usage is this month's spend for a user (or everyone when userID == "").
type Usage struct {
	Calls       int     `json:"calls"`
	Failed      int     `json:"failed"`
	SpentUSD    float64 `json:"spent_usd"`
	LimitUSD    float64 `json:"limit_usd,omitempty"`
	OwnLimit    bool    `json:"own_limit,omitempty"`
	PricesAsOf  string  `json:"prices_as_of"`
}

func (s *Store) MonthUsage(ctx context.Context, userID string) (Usage, error) {
	q := `SELECT COUNT(*), COALESCE(SUM(1 - ok), 0), COALESCE(SUM(cost_micros), 0) FROM ai_calls WHERE at >= ?`
	args := []any{s.monthStart()}
	if userID != "" {
		q += ` AND user_id = ?`
		args = append(args, userID)
	}
	var u Usage
	var micros int64
	if err := s.DB.QueryRowContext(ctx, q, args...).Scan(&u.Calls, &u.Failed, &micros); err != nil {
		return u, err
	}
	u.SpentUSD = float64(micros) / 1e6
	u.PricesAsOf = PricesAsOf
	if userID != "" {
		limit, own, err := s.LimitCents(ctx, userID)
		if err != nil {
			return u, err
		}
		u.LimitUSD, u.OwnLimit = float64(limit)/100, own
	}
	return u, nil
}

// SpecFor builds a spec for one provider and model (for "test this provider").
func (s *Store) SpecFor(ctx context.Context, p Provider, model string) (Spec, error) {
	key, err := s.providerKey(p)
	if err != nil {
		return Spec{}, err
	}
	return Spec{Kind: p.Kind, BaseURL: p.BaseURL, APIKey: key, Model: model, ProviderID: &p.ID, ProviderName: p.Name,
		Source: "database"}, nil
}

// Reencrypt re-seals every stored key with the current master key. Run it
// after adding a new key version; then the old one can be retired.
func (s *Store) Reencrypt(ctx context.Context) (int, error) {
	ps, err := s.Providers(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range ps {
		if p.sealed == "" || crypto.Version(p.sealed) == s.Keys.Current() {
			continue
		}
		plain, err := s.providerKey(p)
		if err != nil {
			return n, fmt.Errorf("provider %s: %w", p.Name, err)
		}
		sealed, err := s.Keys.Seal(keyContext(p.ID), plain)
		if err != nil {
			return n, err
		}
		if _, err := s.DB.ExecContext(ctx, `UPDATE ai_providers SET api_key_ciphertext = ? WHERE id = ?`, sealed, p.ID); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}
