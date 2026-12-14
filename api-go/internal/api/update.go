package api

import "net/http"

func (s *Server) updateStatus(w http.ResponseWriter, r *http.Request, _ *req) {
	v, err := s.Updates.View(r.Context())
	if err != nil {
		s.Log.Warn("asking the updater", "err", err)
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) updateStart(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct {
		To string `json:"to"`
	}
	readJSON(r, &in)
	status, msg, err := s.Updates.Start(r.Context(), in.To)
	if status != http.StatusAccepted {
		s.fail(w, status, msg, err)
		return
	}
	s.audit(r.Context(), rq, "app.update_started", "version", in.To, nil)
	writeJSON(w, status, map[string]string{"to": in.To})
}
