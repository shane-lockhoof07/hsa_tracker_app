package api

import (
	"database/sql"
	"errors"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"hsa-app/internal/ai"
	"hsa-app/internal/crypto"
	"hsa-app/internal/netguard"
	"hsa-app/internal/ocr"
)

func (s *Server) aiListProviders(w http.ResponseWriter, r *http.Request, rq *req) {
	ps, err := s.AI.Providers(r.Context())
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"providers": ps, "can_save_keys": s.AI.Keys.Configured()})
}

type providerBody struct {
	Name    *string `json:"name"`
	Kind    *string `json:"kind"`
	BaseURL *string `json:"base_url"`
	APIKey  *string `json:"api_key"`
}

// providerError explains a refused save.
func (s *Server) providerError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, crypto.ErrNoKey):
		s.fail(w, http.StatusConflict, "Saving keys needs a master key (HSA_MASTER_KEYS) on the server", nil)
	case errors.Is(err, netguard.ErrBlocked):
		s.fail(w, http.StatusBadRequest, "Base URL: "+err.Error(), nil)
	case strings.Contains(err.Error(), "exists") || strings.Contains(err.Error(), "needs a base URL"):
		s.fail(w, http.StatusBadRequest, err.Error(), nil)
	default:
		s.fail(w, 500, "", err)
	}
}

func needsKeyMessage(kind string) string {
	if kind == ai.KindModelHub {
		return "A model-hub provider needs its app token (model-hub client-add hsa --role app)"
	}
	return "An Anthropic provider needs an API key"
}

func cleanKey(k *string) *string {
	if k == nil {
		return nil
	}
	v := strings.TrimSpace(*k)
	return &v
}

func (s *Server) aiCreateProvider(w http.ResponseWriter, r *http.Request, rq *req) {
	var in providerBody
	if !readJSON(r, &in) || in.Name == nil || in.Kind == nil || !ai.ValidKind(*in.Kind) {
		s.fail(w, http.StatusBadRequest, "Give a name and a kind (anthropic, openai_compatible, model_hub or tesseract)", nil)
		return
	}
	name := strings.TrimSpace(*in.Name)
	if name == "" || len(name) > 64 {
		s.fail(w, http.StatusBadRequest, "Name: 1-64 characters", nil)
		return
	}
	base := ""
	if in.BaseURL != nil {
		base = *in.BaseURL
	}
	url, err := ai.CheckBaseURL(r.Context(), *in.Kind, base)
	if err != nil {
		s.providerError(w, err)
		return
	}
	key := cleanKey(in.APIKey)
	if ai.NeedsKey(*in.Kind) && (key == nil || *key == "") {
		s.fail(w, http.StatusBadRequest, needsKeyMessage(*in.Kind), nil)
		return
	}
	id, err := s.AI.SaveProvider(r.Context(), 0, ai.ProviderInput{Name: name, Kind: *in.Kind, BaseURL: url, APIKey: key}, rq.User.ID)
	if err != nil {
		s.providerError(w, err)
		return
	}
	s.audit(r.Context(), rq, "ai.provider_created", "ai_provider", strconv.FormatInt(id, 10),
		map[string]any{"name": name, "kind": *in.Kind, "base_url": url})
	p, _ := s.AI.Provider(r.Context(), id)
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) loadProvider(w http.ResponseWriter, r *http.Request) (ai.Provider, bool) {
	id, err := strconv.ParseInt(r.PathValue("pid"), 10, 64)
	if err != nil {
		notFound(w, "Provider")
		return ai.Provider{}, false
	}
	p, err := s.AI.Provider(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		notFound(w, "Provider")
		return p, false
	} else if err != nil {
		s.fail(w, 500, "", err)
		return p, false
	}
	return p, true
}

func (s *Server) aiUpdateProvider(w http.ResponseWriter, r *http.Request, rq *req) {
	p, ok := s.loadProvider(w, r)
	if !ok {
		return
	}
	var in providerBody
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	if in.Kind != nil && *in.Kind != p.Kind {
		s.fail(w, http.StatusBadRequest, "A provider's kind can't change; add a new provider instead", nil)
		return
	}
	name, base := p.Name, p.BaseURL
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" || len(name) > 64 {
			s.fail(w, http.StatusBadRequest, "Name: 1-64 characters", nil)
			return
		}
	}
	if in.BaseURL != nil {
		base = *in.BaseURL
	}
	url, err := ai.CheckBaseURL(r.Context(), p.Kind, base)
	if err != nil {
		s.providerError(w, err)
		return
	}
	key := cleanKey(in.APIKey)
	if key != nil && *key == "" && ai.NeedsKey(p.Kind) {
		s.fail(w, http.StatusBadRequest, needsKeyMessage(p.Kind), nil)
		return
	}
	if _, err := s.AI.SaveProvider(r.Context(), p.ID, ai.ProviderInput{Name: name, Kind: p.Kind, BaseURL: url, APIKey: key}, rq.User.ID); err != nil {
		s.providerError(w, err)
		return
	}
	s.audit(r.Context(), rq, "ai.provider_updated", "ai_provider", strconv.FormatInt(p.ID, 10),
		map[string]any{"name": name, "base_url": url, "key_changed": key != nil})
	p, _ = s.AI.Provider(r.Context(), p.ID)
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) aiDeleteProvider(w http.ResponseWriter, r *http.Request, rq *req) {
	p, ok := s.loadProvider(w, r)
	if !ok {
		return
	}
	if err := s.AI.DeleteProvider(r.Context(), p.ID); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "ai.provider_deleted", "ai_provider", strconv.FormatInt(p.ID, 10), map[string]any{"name": p.Name})
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) aiTestProvider(w http.ResponseWriter, r *http.Request, rq *req) {
	p, ok := s.loadProvider(w, r)
	if !ok {
		return
	}
	var in struct{ Model string }
	readJSON(r, &in)
	in.Model = strings.TrimSpace(in.Model)
	if in.Model == "" && p.Kind != ai.KindTesseract {
		s.fail(w, http.StatusBadRequest, "Give a model to test", nil)
		return
	}
	spec, err := s.AI.SpecFor(r.Context(), p, in.Model)
	if err != nil {
		s.providerError(w, err)
		return
	}
	if p.BaseURL != "" {
		if _, err := ai.CheckBaseURL(r.Context(), p.Kind, p.BaseURL); err != nil {
			s.providerError(w, err)
			return
		}
	}
	err = s.Worker.Test(r.Context(), spec)
	s.audit(r.Context(), rq, "ai.provider_tested", "ai_provider", strconv.FormatInt(p.ID, 10),
		map[string]any{"model": in.Model, "ok": err == nil})
	if err != nil {
		class := "error"
		var we *ocr.WorkerError
		if errors.As(err, &we) {
			class = we.Class
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error_class": class})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// tierView is what the admin page shows for one tier: the effective choice
// (never the key) and where it came from.
type tierView struct {
	ProviderID       *int64 `json:"provider_id"`
	ProviderName     string `json:"provider_name"`
	Kind             string `json:"kind"`
	Model            string `json:"model"`
	Effort           string `json:"effort"`
	Fallback         string `json:"fallback"`
	Source           string `json:"source"` // database | environment | "" (not configured)
	SupportsFallback bool   `json:"supports_fallback"`
	Problem          string `json:"problem,omitempty"`
}

func (s *Server) tierView(r *http.Request, route, tier string) tierView {
	spec, err := s.AI.Resolve(r.Context(), route, tier)
	if err != nil {
		def := ai.Routes[route].Fast
		if tier == ai.Strong {
			def = ai.Routes[route].Strong
		}
		return tierView{Model: def.Model, Effort: def.Effort, Problem: err.Error()}
	}
	return tierView{ProviderID: spec.ProviderID, ProviderName: spec.ProviderName, Kind: spec.Kind, Model: spec.Model,
		Effort: spec.Effort, Fallback: spec.Fallback, Source: spec.Source,
		SupportsFallback: spec.Kind == ai.KindAnthropic && ai.FallbackModels[spec.Model]}
}

func (s *Server) aiListRoutes(w http.ResponseWriter, r *http.Request, rq *req) {
	names := make([]string, 0, len(ai.Routes))
	for n := range ai.Routes {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []map[string]any
	for _, n := range names {
		policy, err := s.AI.Policy(r.Context(), n)
		if err != nil {
			s.fail(w, 500, "", err)
			return
		}
		def := ai.Routes[n]
		out = append(out, map[string]any{"route": n, "description": def.Description, "policy": policy,
			"fast": s.tierView(r, n, ai.Fast), "strong": s.tierView(r, n, ai.Strong),
			"default_fast_model": def.Fast.Model, "default_strong_model": def.Strong.Model})
	}
	var fallbackModels []string
	for m := range ai.FallbackModels {
		fallbackModels = append(fallbackModels, m)
	}
	sort.Strings(fallbackModels)
	writeJSON(w, http.StatusOK, map[string]any{"routes": out, "fallback_capable_models": fallbackModels,
		"prices_as_of": ai.PricesAsOf})
}

func (s *Server) aiSaveRoute(w http.ResponseWriter, r *http.Request, rq *req) {
	name := r.PathValue("route")
	def, ok := ai.Routes[name]
	if !ok {
		notFound(w, "Route")
		return
	}
	var in ai.Route
	if !readJSON(r, &in) || !ai.ValidPolicy(in.Policy) || !ai.ValidEffort(in.FastEffort) || !ai.ValidEffort(in.StrongEffort) {
		s.fail(w, http.StatusBadRequest, "Policy must be fast_then_refine, strong_only or fast_only; effort low…max", nil)
		return
	}
	in.Route = name
	for _, t := range []struct {
		label    string
		pid      *int64
		model    *string
		fallback string
		def      string
	}{{"Fast", in.FastProvider, &in.FastModel, in.FastFallback, def.Fast.Model},
		{"Strong", in.StrongProvider, &in.StrongModel, in.StrongFallback, def.Strong.Model}} {
		*t.model = strings.TrimSpace(*t.model)
		if len(*t.model) > 128 || len(t.fallback) > 128 {
			s.fail(w, http.StatusBadRequest, t.label+": model names are at most 128 characters", nil)
			return
		}
		kind := ai.KindAnthropic
		if t.pid != nil {
			p, err := s.AI.Provider(r.Context(), *t.pid)
			if err != nil {
				s.fail(w, http.StatusBadRequest, t.label+": no such provider", nil)
				return
			}
			kind = p.Kind
		}
		model := *t.model
		if model == "" {
			model = t.def
		}
		if problem := ai.FallbackProblem(kind, model, t.fallback); problem != "" {
			s.fail(w, http.StatusUnprocessableEntity, t.label+" fallback: "+problem, nil)
			return
		}
	}
	if err := s.AI.SaveRoute(r.Context(), in, rq.User.ID); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "ai.route_updated", "ai_route", name, map[string]any{"policy": in.Policy,
		"fast_model": in.FastModel, "strong_model": in.StrongModel})
	s.aiListRoutes(w, r, rq)
}

func usd(cents int64) float64 { return float64(cents) / 100 }

func centsFrom(v float64) (int64, bool) {
	if math.IsNaN(v) || v < 0 || v > 100_000 {
		return 0, false
	}
	return int64(math.Round(v * 100)), true
}

func (s *Server) aiLimits(w http.ResponseWriter, r *http.Request, rq *req) {
	ctx := r.Context()
	def, err := s.AI.DefaultLimitCents(ctx)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	us, err := s.Users.List(ctx)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	people := []map[string]any{}
	for _, u := range us {
		usage, err := s.AI.MonthUsage(ctx, u.ID)
		if err != nil {
			s.fail(w, 500, "", err)
			return
		}
		people = append(people, map[string]any{"user_id": u.ID, "username": u.Username,
			"display_name": u.DisplayName, "usage": usage})
	}
	total, err := s.AI.MonthUsage(ctx, "")
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"default_usd": usd(def), "users": people, "total": total})
}

func (s *Server) aiSetDefaultLimit(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ USD *float64 }
	if !readJSON(r, &in) || in.USD == nil {
		s.fail(w, http.StatusBadRequest, "Give a monthly limit in dollars (0-100000)", nil)
		return
	}
	c, ok := centsFrom(*in.USD)
	if !ok {
		s.fail(w, http.StatusBadRequest, "Give a monthly limit in dollars (0-100000)", nil)
		return
	}
	if err := s.AI.SetDefaultLimitCents(r.Context(), c); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "ai.limit_default_set", "", "", map[string]any{"usd": usd(c)})
	s.aiLimits(w, r, rq)
}

func (s *Server) aiSetUserLimit(w http.ResponseWriter, r *http.Request, rq *req) {
	u, err := s.Users.Get(r.Context(), r.PathValue("uid"))
	if err != nil || u.Unclaimed() {
		notFound(w, "User")
		return
	}
	var in struct{ USD *float64 }
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	cents := int64(-1) // null = back to the default
	if in.USD != nil {
		c, ok := centsFrom(*in.USD)
		if !ok {
			s.fail(w, http.StatusBadRequest, "Give a monthly limit in dollars (0-100000), or null for the default", nil)
			return
		}
		cents = c
	}
	if err := s.AI.SetUserLimit(r.Context(), u.ID, cents); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "ai.limit_user_set", "user", u.ID, map[string]any{"usd": in.USD})
	s.aiLimits(w, r, rq)
}

func (s *Server) myUsage(w http.ResponseWriter, r *http.Request, rq *req) {
	u, err := s.AI.MonthUsage(r.Context(), rq.User.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}
