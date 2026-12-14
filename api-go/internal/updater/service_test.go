package updater

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestService(t *testing.T) {
	ctx := context.Background()
	s := &Service{Version: "v1.0.0", Command: "~/update.sh --version {version}"}
	if v, err := s.View(ctx); err != nil || v.Status != nil || v.Unreachable || !strings.HasSuffix(v.Command, "VERSION") {
		t.Fatalf("no updater: %+v %v", v, err)
	}
	if code, _, _ := s.Start(ctx, "v1.1.0"); code != http.StatusConflict {
		t.Fatal("no updater, start:", code)
	}

	answer, asked, down := "", 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case down:
			w.WriteHeader(500)
		case r.Header.Get("Authorization") != "Bearer tok":
			w.WriteHeader(401)
		case r.Method == "GET" && r.URL.Path == "/v1/app":
			w.Write([]byte(answer))
		case r.Method == "POST" && r.URL.Path == "/v1/app/update":
			asked++
			if asked > 1 {
				w.WriteHeader(409)
				w.Write([]byte(`{"error":"busy","code":"busy"}`))
				return
			}
			w.WriteHeader(202)
		}
	}))
	defer srv.Close()
	s.Client = New(srv.URL+"/", "tok")

	answer = `{"app":"x","current":"v1.0.0","latest":"v1.1.0","update_available":true,"can_update":true,"release_url":"https://github.com/x/y","job":{"phase":"watching"}}`
	v, err := s.View(ctx)
	if err != nil || !v.Status.CanUpdate || !v.Status.Job.Running() || v.Status.URL == "" || !strings.HasSuffix(v.Command, " v1.1.0") {
		t.Fatalf("%+v %v", v, err)
	}
	answer = `{"latest":"v9; rm -rf","release_url":"javascript:alert(1)"}`
	if v, _ := s.View(ctx); v.Status.URL != "" || !strings.HasSuffix(v.Command, "VERSION") {
		t.Fatalf("%+v", v)
	}
	if code, _, _ := s.Start(ctx, "latest"); code != http.StatusBadRequest || asked != 0 {
		t.Fatal("not a version:", code, asked)
	}
	if code, msg, err := s.Start(ctx, "v1.1.0"); code != http.StatusAccepted || msg != "" || err != nil {
		t.Fatal(code, msg, err)
	}
	if code, msg, _ := s.Start(ctx, "v1.1.0"); code != http.StatusConflict || msg != "Not updating: busy" {
		t.Fatal(code, msg)
	}
	down = true
	if v, err := s.View(ctx); err == nil || !v.Unreachable || v.Status != nil || v.Version != "v1.0.0" {
		t.Fatalf("%+v %v", v, err)
	}
	if code, _, _ := s.Start(ctx, "v1.1.0"); code != http.StatusBadGateway {
		t.Fatal("down:", code)
	}
}
