package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"hsa-app/internal/auth"
	"hsa-app/internal/users"
)

func cookie(tok string) *http.Cookie { return &http.Cookie{Name: auth.CookieName, Value: tok} }

// withPassword gives persona a real password.
func (w *world) withPassword(who, pw string) {
	h, err := auth.Hash(context.Background(), pw)
	if err != nil {
		w.t.Fatal(err)
	}
	w.srv.Users.SetPassword(context.Background(), w.ids[who], h)
}

func (w *world) login(user, pw string) *testRecorder {
	r := w.json("", "POST", "/api/auth/login", map[string]string{"username": user, "password": pw})
	return &testRecorder{r.Code, r.Result().Cookies(), r.Body.String()}
}

type testRecorder struct {
	Code    int
	Cookies []*http.Cookie
	Body    string
}

func TestLoginSetsASecureSessionCookie(t *testing.T) {
	w := newWorld(t)
	w.withPassword("owner", "correct horse battery")
	r := w.login("OWNER", "correct horse battery") // usernames are case-insensitive
	if r.Code != 200 || len(r.Cookies) != 1 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	c := r.Cookies[0]
	if c.Name != auth.CookieName || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || len(c.Value) < 40 {
		t.Fatalf("cookie %+v", c)
	}
	if strings.Contains(r.Body, "argon2") || strings.Contains(r.Body, "password") {
		t.Fatalf("leaks the hash: %s", r.Body)
	}
	// The database holds only the token's hash.
	var n int
	w.srv.Store.DB.QueryRow(`SELECT COUNT(*) FROM sessions WHERE id = ?`, c.Value).Scan(&n)
	if n != 0 {
		t.Fatal("raw token stored")
	}
	w.tokens["fresh"] = c.Value
	if me := w.do("fresh", "GET", "/api/auth/me", nil, ""); me.Code != 200 || !strings.Contains(me.Body.String(), "Family HSA") {
		t.Fatalf("%d %s", me.Code, me.Body)
	}
}

func TestWrongPasswordsAndUnknownUsersLookTheSame(t *testing.T) {
	w := newWorld(t)
	w.withPassword("owner", "correct horse battery")
	a := w.login("owner", "wrong password!!")
	b := w.login("nobody-here", "wrong password!!")
	if a.Code != 401 || b.Code != 401 || a.Body != b.Body {
		t.Fatalf("%d %q / %d %q", a.Code, a.Body, b.Code, b.Body)
	}
	// The placeholder admin has no password and can't be signed in as.
	if r := w.login("__unclaimed__", ""); r.Code != 400 {
		t.Fatalf("%d", r.Code)
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	w := newWorld(t)
	w.withPassword("owner", "correct horse battery")
	for i := 0; i < 5; i++ {
		w.login("owner", "wrong password!!")
	}
	if r := w.login("owner", "correct horse battery"); r.Code != 429 {
		t.Fatalf("6th try with the right password: %d", r.Code)
	}
	// Per address: 20 attempts across any usernames.
	w2 := newWorld(t)
	for i := 0; i < 20; i++ {
		w2.login("user"+string(rune('a'+i)), "wrong password!!")
	}
	if r := w2.login("owner", "anything at all"); r.Code != 429 {
		t.Fatalf("21st attempt from one address: %d", r.Code)
	}
}

func TestPasswordChangeSignsOutOtherSessions(t *testing.T) {
	w := newWorld(t)
	w.withPassword("owner", "correct horse battery")
	other := w.login("owner", "correct horse battery").Cookies[0].Value
	if r := w.json("owner", "POST", "/api/auth/password", map[string]string{"current_password": "nope nope nope", "new_password": "a brand new password"}); r.Code != 400 {
		t.Fatalf("wrong current: %d", r.Code)
	}
	if r := w.json("owner", "POST", "/api/auth/password", map[string]string{"current_password": "correct horse battery", "new_password": "short"}); r.Code != 400 {
		t.Fatalf("weak: %d", r.Code)
	}
	if r := w.json("owner", "POST", "/api/auth/password", map[string]string{"current_password": "correct horse battery", "new_password": "a brand new password"}); r.Code != 204 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	w.tokens["other"] = other
	if r := w.do("other", "GET", "/api/auth/me", nil, ""); r.Code != 401 {
		t.Fatal("the other session must be gone")
	}
	if r := w.do("owner", "GET", "/api/auth/me", nil, ""); r.Code != 200 {
		t.Fatal("this session stays")
	}
}

func TestLogoutAndLogoutEverywhere(t *testing.T) {
	w := newWorld(t)
	if r := w.do("viewer", "POST", "/api/auth/logout", nil, ""); r.Code != 204 {
		t.Fatal(r.Code)
	}
	if r := w.do("viewer", "GET", "/api/auth/me", nil, ""); r.Code != 401 {
		t.Fatal("logged out")
	}
	w.do("owner", "POST", "/api/auth/logout-everywhere", nil, "")
	if r := w.do("owner", "GET", "/api/auth/me", nil, ""); r.Code != 401 {
		t.Fatal("everywhere")
	}
}

func TestDeactivatingAUserEndsTheirSessions(t *testing.T) {
	w := newWorld(t)
	if r := w.json("admin", "PATCH", "/api/admin/users/"+w.ids["viewer"], map[string]any{"is_active": false}); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if r := w.do("viewer", "GET", "/api/auth/me", nil, ""); r.Code != 401 {
		t.Fatal("deactivated user still signed in")
	}
}

func TestTheLastAdminCantBeRemoved(t *testing.T) {
	w := newWorld(t)
	w.withPassword("admin", "admin password 123")
	for _, change := range []map[string]any{{"role": "member"}, {"is_active": false}} {
		if r := w.json("admin", "PATCH", "/api/admin/users/"+w.ids["admin"], change); r.Code != 409 {
			t.Errorf("%v: %d", change, r.Code)
		}
	}
}

func TestAdminCreatesUsers(t *testing.T) {
	w := newWorld(t)
	body := map[string]string{"username": "Partner", "display_name": "Partner", "password": "partner password", "role": "member"}
	r := w.json("admin", "POST", "/api/admin/users", body)
	if r.Code != 201 || strings.Contains(r.Body.String(), "argon2") {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if r := w.json("admin", "POST", "/api/admin/users", body); r.Code != 409 {
		t.Fatalf("duplicate: %d", r.Code)
	}
	if l := w.login("partner", "partner password"); l.Code != 200 {
		t.Fatalf("new user can sign in: %d", l.Code)
	}
}

func TestMembersAndTheLastOwner(t *testing.T) {
	w := newWorld(t)
	if r := w.json("owner", "POST", w.acct("/members"), map[string]string{"username": "stranger", "role": "viewer"}); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body)
	}
	if r := w.do("stranger", "GET", w.acct("/receipts"), nil, ""); r.Code != 200 {
		t.Fatal("new viewer can read")
	}
	if r := w.json("owner", "POST", w.acct("/members"), map[string]string{"username": "ghost", "role": "viewer"}); r.Code != 400 {
		t.Fatal("unknown user")
	}
	if r := w.json("owner", "PUT", w.acct("/members/"+w.ids["owner"]), map[string]string{"role": "viewer"}); r.Code != 409 {
		t.Fatalf("demoting the only owner: %d", r.Code)
	}
	if r := w.do("owner", "POST", w.acct("/leave"), nil, ""); r.Code != 409 {
		t.Fatalf("the only owner leaving: %d", r.Code)
	}
	if r := w.do("viewer", "POST", w.acct("/leave"), nil, ""); r.Code != 204 {
		t.Fatal("a viewer may leave")
	}
	if r := w.do("viewer", "GET", w.acct("/receipts"), nil, ""); r.Code != 404 {
		t.Fatal("and then sees nothing")
	}
}

func TestAccountsAreSeparate(t *testing.T) {
	w := newWorld(t)
	rid := w.newReceipt("family")
	// The stranger makes their own account and uploads into it.
	r := w.json("stranger", "POST", "/api/accounts", map[string]string{"name": "Mine"})
	if r.Code != 201 {
		t.Fatalf("%d", r.Code)
	}
	mine := decode[users.Account](t, r).ID
	if mine == w.account {
		t.Fatal("new account id")
	}
	if r := w.do("stranger", "GET", "/api/receipts/"+rid, nil, ""); r.Code != 404 {
		t.Fatal("can't see the family's receipt")
	}
	if r := w.do("owner", "GET", "/api/accounts/"+strconv.FormatInt(mine, 10)+"/receipts", nil, ""); r.Code != 404 {
		t.Fatal("the family can't see the stranger's account")
	}
}

func TestAuditLogIsAppendOnly(t *testing.T) {
	w := newWorld(t)
	w.login("owner", "wrong password!!")
	ev := w.do("admin", "GET", "/api/admin/audit?action=login.failed", nil, "")
	if ev.Code != 200 || !strings.Contains(ev.Body.String(), "login.failed") {
		t.Fatalf("%d %s", ev.Code, ev.Body)
	}
	for _, q := range []string{`UPDATE audit_log SET action = 'x'`, `DELETE FROM audit_log`} {
		if _, err := w.srv.Store.DB.Exec(q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", q, err)
		}
	}
}

func TestABusySignInSaysTryAgain(t *testing.T) {
	w, r := newWorld(t), httptest.NewRecorder()
	w.srv.hashFailed(r, auth.ErrBusy)
	if r.Code != 503 || r.Header().Get("Retry-After") == "" || !strings.Contains(r.Body.String(), "Try again") {
		t.Fatalf("%d %v %s", r.Code, r.Header(), r.Body)
	}
}
