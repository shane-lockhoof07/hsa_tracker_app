package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"hsa-app/internal/auth"
	"hsa-app/internal/users"
)

// ---------------------------------------------------------------- auth --

func (s *Server) login(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Username, Password string }
	if !readJSON(r, &in) || in.Username == "" || in.Password == "" {
		s.fail(w, http.StatusBadRequest, "Username and password are required", nil)
		return
	}
	ctx := r.Context()
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if wait := s.LoginByIP.RetryAfter(rq.IP); wait > 0 {
		s.throttled(w, r, rq, name, wait)
		return
	}
	if wait := s.LoginByUser.RetryAfter(name); wait > 0 {
		s.LoginByIP.Hit(rq.IP)
		s.throttled(w, r, rq, name, wait)
		return
	}
	s.LoginByIP.Hit(rq.IP)
	u, err := s.Users.ByUsername(ctx, name)
	hash := ""
	if err == nil && u.Active {
		hash = u.PasswordHash
	}
	// Always verify, even for an unknown user, so timing reveals nothing.
	ok, err := auth.Verify(ctx, hash, in.Password)
	if err != nil {
		s.hashFailed(w, err)
		return
	}
	if !ok {
		s.LoginByUser.Hit(name)
		s.audit(ctx, rq, "login.failed", "user", "", map[string]any{"username": name})
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "Invalid username or password"})
		return
	}
	s.LoginByUser.Reset(name)
	token, err := s.Sessions.Create(ctx, u.ID, r.UserAgent())
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.Users.TouchLogin(ctx, u.ID)
	rq.User = &u
	s.audit(ctx, rq, "login.succeeded", "user", u.ID, nil)
	s.Sessions.SetCookie(w, token)
	s.writeMe(w, r, &u)
}

func (s *Server) throttled(w http.ResponseWriter, r *http.Request, rq *req, name string, wait int) {
	s.audit(r.Context(), rq, "login.throttled", "user", "", map[string]any{"username": name})
	w.Header().Set("Retry-After", strconv.Itoa(wait))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "Too many attempts. Try again later."})
}

// hashFailed answers when a password couldn't be hashed or checked.
func (s *Server) hashFailed(w http.ResponseWriter, err error) {
	if errors.Is(err, auth.ErrBusy) {
		w.Header().Set("Retry-After", "5")
		s.fail(w, http.StatusServiceUnavailable, "Too many people are signing in at once. Try again in a moment.", nil)
		return
	}
	s.fail(w, http.StatusBadRequest, err.Error(), nil)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request, rq *req) {
	s.Sessions.Revoke(r.Context(), rq.Token)
	s.Sessions.ClearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) logoutEverywhere(w http.ResponseWriter, r *http.Request, rq *req) {
	if err := s.Sessions.RevokeAll(r.Context(), rq.User.ID, ""); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "sessions.revoked_all", "user", rq.User.ID, nil)
	s.Sessions.ClearCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) me(w http.ResponseWriter, r *http.Request, rq *req) {
	s.writeMe(w, r, rq.User)
}

func (s *Server) writeMe(w http.ResponseWriter, r *http.Request, u *users.User) {
	accts, err := s.Users.Accounts(r.Context(), u.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"user": u, "accounts": accts})
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	ctx := r.Context()
	name := rq.User.Username
	if wait := s.LoginByUser.RetryAfter(name); wait > 0 {
		s.throttled(w, r, rq, name, wait)
		return
	}
	ok, err := auth.Verify(ctx, rq.User.PasswordHash, in.Current)
	if err != nil {
		s.hashFailed(w, err)
		return
	}
	if !ok {
		s.LoginByUser.Hit(name)
		s.audit(ctx, rq, "password.change_failed", "user", rq.User.ID, nil)
		s.fail(w, http.StatusBadRequest, "The current password is wrong", nil)
		return
	}
	hash, err := auth.Hash(ctx, in.New)
	if err != nil {
		s.hashFailed(w, err)
		return
	}
	if err := s.Users.SetPassword(ctx, rq.User.ID, hash); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	// Everyone else signed in as this user is signed out.
	s.Sessions.RevokeAll(ctx, rq.User.ID, rq.Token)
	s.audit(ctx, rq, "password.changed", "user", rq.User.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// ------------------------------------------------------------ accounts --

func (s *Server) listAccounts(w http.ResponseWriter, r *http.Request, rq *req) {
	accts, err := s.Users.Accounts(r.Context(), rq.User.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, accts)
}

func accountName(n string) (string, bool) {
	n = strings.TrimSpace(n)
	return n, n != "" && len([]rune(n)) <= 80
}

func (s *Server) createAccount(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Name string }
	readJSON(r, &in)
	name, ok := accountName(in.Name)
	if !ok {
		s.fail(w, http.StatusBadRequest, "Give the account a name (up to 80 characters)", nil)
		return
	}
	a, err := s.Users.CreateAccount(r.Context(), name, rq.User.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "account.created", "account", strconv.FormatInt(a.ID, 10), map[string]any{"name": name})
	writeJSON(w, http.StatusCreated, a)
}

func (s *Server) getAccount(w http.ResponseWriter, r *http.Request, rq *req) {
	accts, err := s.Users.Accounts(r.Context(), rq.User.ID)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	for _, a := range accts {
		if a.ID == rq.Account {
			writeJSON(w, http.StatusOK, a)
			return
		}
	}
	notFound(w, "Account")
}

func (s *Server) renameAccount(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Name string }
	readJSON(r, &in)
	name, ok := accountName(in.Name)
	if !ok {
		s.fail(w, http.StatusBadRequest, "Give the account a name (up to 80 characters)", nil)
		return
	}
	if err := s.Users.RenameAccount(r.Context(), rq.Account, name); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "account.renamed", "account", strconv.FormatInt(rq.Account, 10), map[string]any{"name": name})
	s.getAccount(w, r, rq)
}

func (s *Server) listMembers(w http.ResponseWriter, r *http.Request, rq *req) {
	ms, err := s.Users.Members(r.Context(), rq.Account)
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, ms)
}

func (s *Server) memberError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, users.ErrLastOwner):
		s.fail(w, http.StatusConflict, "An account must keep at least one owner", nil)
	case errors.Is(err, users.ErrNotFound):
		notFound(w, "Member")
	default:
		s.fail(w, 500, "", err)
	}
}

func (s *Server) addMember(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Username, Role string }
	if !readJSON(r, &in) || !users.ValidMemberRole(in.Role) {
		s.fail(w, http.StatusBadRequest, "Give a username and a role (owner, contributor or viewer)", nil)
		return
	}
	u, err := s.Users.ByUsername(r.Context(), in.Username)
	if err != nil || !u.Active || u.Unclaimed() {
		// Same answer whether the user doesn't exist or is inactive.
		s.fail(w, http.StatusBadRequest, "No such user", nil)
		return
	}
	if err := s.Users.SetMember(r.Context(), rq.Account, u.ID, in.Role); err != nil {
		s.memberError(w, err)
		return
	}
	s.audit(r.Context(), rq, "member.added", "account", strconv.FormatInt(rq.Account, 10),
		map[string]any{"user": u.ID, "role": in.Role})
	s.listMembers(w, r, rq)
}

func (s *Server) setMemberRole(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Role string }
	if !readJSON(r, &in) || !users.ValidMemberRole(in.Role) {
		s.fail(w, http.StatusBadRequest, "Role must be owner, contributor or viewer", nil)
		return
	}
	uid := r.PathValue("uid")
	if role, err := s.Users.MemberRole(r.Context(), rq.Account, uid); err != nil || role == "" {
		notFound(w, "Member")
		return
	}
	if err := s.Users.SetMember(r.Context(), rq.Account, uid, in.Role); err != nil {
		s.memberError(w, err)
		return
	}
	s.audit(r.Context(), rq, "member.updated", "account", strconv.FormatInt(rq.Account, 10),
		map[string]any{"user": uid, "role": in.Role})
	s.listMembers(w, r, rq)
}

func (s *Server) removeMember(w http.ResponseWriter, r *http.Request, rq *req) {
	uid := r.PathValue("uid")
	if err := s.Users.RemoveMember(r.Context(), rq.Account, uid); err != nil {
		s.memberError(w, err)
		return
	}
	s.audit(r.Context(), rq, "member.removed", "account", strconv.FormatInt(rq.Account, 10), map[string]any{"user": uid})
	s.listMembers(w, r, rq)
}

func (s *Server) leaveAccount(w http.ResponseWriter, r *http.Request, rq *req) {
	if err := s.Users.RemoveMember(r.Context(), rq.Account, rq.User.ID); err != nil {
		s.memberError(w, err)
		return
	}
	s.audit(r.Context(), rq, "member.left", "account", strconv.FormatInt(rq.Account, 10), nil)
	w.WriteHeader(http.StatusNoContent)
}

// --------------------------------------------------------------- admin --

func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request, rq *req) {
	us, err := s.Users.List(r.Context())
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, us)
}

func (s *Server) adminCreateUser(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Password    string `json:"password"`
		Role        string `json:"role"`
	}
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	in.Username = strings.ToLower(strings.TrimSpace(in.Username))
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	if in.Role == "" {
		in.Role = users.RoleMember
	}
	if !users.ValidUsername(in.Username) || in.DisplayName == "" || len(in.DisplayName) > 80 ||
		(in.Role != users.RoleAdmin && in.Role != users.RoleMember) {
		s.fail(w, http.StatusBadRequest, "Username: 2-32 of a-z 0-9 . _ - ; a display name; role admin or member", nil)
		return
	}
	hash, err := auth.Hash(r.Context(), in.Password)
	if err != nil {
		s.hashFailed(w, err)
		return
	}
	u, err := s.Users.Create(r.Context(), in.Username, in.DisplayName, hash, in.Role)
	if errors.Is(err, users.ErrTaken) {
		s.fail(w, http.StatusConflict, "That username is taken", nil)
		return
	} else if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.audit(r.Context(), rq, "user.created", "user", u.ID, map[string]any{"username": u.Username, "role": u.Role})
	writeJSON(w, http.StatusCreated, u)
}

func (s *Server) adminUpdateUser(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct {
		DisplayName *string `json:"display_name"`
		Role        *string `json:"role"`
		Active      *bool   `json:"is_active"`
	}
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	ctx := r.Context()
	u, err := s.Users.Get(ctx, r.PathValue("uid"))
	if err != nil || u.Unclaimed() {
		notFound(w, "User")
		return
	}
	wasActiveAdmin := u.IsAdmin() && u.Active
	if in.DisplayName != nil {
		d := strings.TrimSpace(*in.DisplayName)
		if d == "" || len(d) > 80 {
			s.fail(w, http.StatusBadRequest, "Display name: 1-80 characters", nil)
			return
		}
		u.DisplayName = d
	}
	if in.Role != nil {
		if *in.Role != users.RoleAdmin && *in.Role != users.RoleMember {
			s.fail(w, http.StatusBadRequest, "Role must be admin or member", nil)
			return
		}
		u.Role = *in.Role
	}
	if in.Active != nil {
		u.Active = *in.Active
	}
	if wasActiveAdmin && !(u.IsAdmin() && u.Active) {
		if n, err := s.Users.ActiveAdmins(ctx); err != nil || n <= 1 {
			s.fail(w, http.StatusConflict, "That would leave no administrator", nil)
			return
		}
	}
	if err := s.Users.Update(ctx, u); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	if !u.Active {
		s.Sessions.RevokeAll(ctx, u.ID, "")
	}
	s.audit(ctx, rq, "user.updated", "user", u.ID, map[string]any{"role": u.Role, "is_active": u.Active})
	writeJSON(w, http.StatusOK, u)
}

func (s *Server) adminResetPassword(w http.ResponseWriter, r *http.Request, rq *req) {
	var in struct{ Password string }
	if !readJSON(r, &in) {
		s.fail(w, http.StatusBadRequest, "Invalid request", nil)
		return
	}
	ctx := r.Context()
	u, err := s.Users.Get(ctx, r.PathValue("uid"))
	if err != nil || u.Unclaimed() {
		notFound(w, "User")
		return
	}
	hash, err := auth.Hash(r.Context(), in.Password)
	if err != nil {
		s.hashFailed(w, err)
		return
	}
	if err := s.Users.SetPassword(ctx, u.ID, hash); err != nil {
		s.fail(w, 500, "", err)
		return
	}
	s.Sessions.RevokeAll(ctx, u.ID, "")
	s.audit(ctx, rq, "user.password_reset", "user", u.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) adminAudit(w http.ResponseWriter, r *http.Request, rq *req) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	evs, err := s.Audit.Recent(r.Context(), limit, r.URL.Query().Get("action"))
	if err != nil {
		s.fail(w, 500, "", err)
		return
	}
	writeJSON(w, http.StatusOK, evs)
}
