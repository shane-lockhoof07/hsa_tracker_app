// Package users stores people, HSA accounts and account membership.
package users

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	RoleAdmin  = "admin"
	RoleMember = "member"

	Owner       = "owner"
	Contributor = "contributor"
	Viewer      = "viewer"

	// PlaceholderID owns the receipts migrated from Postgres until
	// `create-admin` claims it.
	PlaceholderID = "00000000000000000000000000000001"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrTaken     = errors.New("that username is taken")
	ErrLastOwner = errors.New("an account must keep at least one owner")
	usernameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)
)

// ValidUsername: 2-32 of a-z 0-9 . _ -, starting with a letter or digit.
func ValidUsername(u string) bool { return usernameRe.MatchString(u) }

// ValidMemberRole reports whether r is an account role.
func ValidMemberRole(r string) bool { return r == Owner || r == Contributor || r == Viewer }

// Rank orders account roles: viewer < contributor < owner.
func Rank(role string) int {
	switch role {
	case Owner:
		return 3
	case Contributor:
		return 2
	case Viewer:
		return 1
	}
	return 0
}

type User struct {
	ID           string     `json:"id"`
	Username     string     `json:"username"`
	DisplayName  string     `json:"display_name"`
	Role         string     `json:"role"`
	Active       bool       `json:"is_active"`
	CreatedAt    time.Time  `json:"created_at"`
	LastLoginAt  *time.Time `json:"last_login_at"`
	PasswordHash string     `json:"-"`
}

func (u User) IsAdmin() bool { return u.Role == RoleAdmin }

// Unclaimed is the placeholder admin before create-admin claims it: it has
// no password and must not be managed, listed or added to accounts. Once
// claimed, the same id is an ordinary (real) admin.
func (u User) Unclaimed() bool { return u.ID == PlaceholderID && u.PasswordHash == "" }

type Account struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	MyRole   string `json:"my_role,omitempty"`
	Members  int    `json:"members,omitempty"`
	Receipts int    `json:"receipts,omitempty"`
}

type Member struct {
	UserID      string `json:"user_id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

type Store struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s Store) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func newID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

const userCols = `id, username, display_name, COALESCE(password_hash, ''), role, is_active, created_at, last_login_at`

func scanUser(row interface{ Scan(...any) error }) (User, error) {
	var u User
	var active int
	var created string
	var last sql.NullString
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &u.Role, &active, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return u, ErrNotFound
	}
	u.Active = active == 1
	u.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	if last.Valid {
		t, _ := time.Parse(time.RFC3339Nano, last.String)
		u.LastLoginAt = &t
	}
	return u, err
}

func (s Store) Get(ctx context.Context, id string) (User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

func (s Store) ByUsername(ctx context.Context, username string) (User, error) {
	return scanUser(s.DB.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE username = ?`, strings.ToLower(username)))
}

// List returns every user except the unclaimed placeholder.
func (s Store) List(ctx context.Context) ([]User, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT `+userCols+` FROM users
		WHERE NOT (id = ? AND password_hash IS NULL) ORDER BY username`, PlaceholderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Create adds a user with a ready-made password hash.
func (s Store) Create(ctx context.Context, username, display, hash, role string) (User, error) {
	u := User{ID: newID(), Username: strings.ToLower(username), DisplayName: display, Role: role, Active: true, CreatedAt: s.now()}
	_, err := s.DB.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, role, is_active, created_at)
		VALUES (?, ?, ?, ?, ?, 1, ?)`, u.ID, u.Username, display, hash, role, ts(u.CreatedAt))
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return u, ErrTaken
	}
	return u, err
}

// Update changes display name, role and active flag.
func (s Store) Update(ctx context.Context, u User) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET display_name = ?, role = ?, is_active = ? WHERE id = ?`,
		u.DisplayName, u.Role, b2i(u.Active), u.ID)
	return err
}

func (s Store) SetPassword(ctx context.Context, id, hash string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ?`, hash, id)
	return err
}

func (s Store) TouchLogin(ctx context.Context, id string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE users SET last_login_at = ? WHERE id = ?`, ts(s.now()), id)
	return err
}

// ActiveAdmins counts admins who can sign in.
func (s Store) ActiveAdmins(ctx context.Context) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE role = 'admin' AND is_active = 1
		AND password_hash IS NOT NULL`).Scan(&n)
	return n, err
}

// Claim turns the placeholder admin into a real one (or, on a fresh install
// with no placeholder, creates an admin). It reports whether it claimed.
func (s Store) Claim(ctx context.Context, username, display, hash string) (User, bool, error) {
	ph, err := s.Get(ctx, PlaceholderID)
	if err == nil && ph.PasswordHash == "" {
		res, err := s.DB.ExecContext(ctx, `UPDATE users SET username = ?, display_name = ?, password_hash = ?, is_active = 1
			WHERE id = ? AND password_hash IS NULL`, strings.ToLower(username), display, hash, PlaceholderID)
		if err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return User{}, false, ErrTaken
			}
			return User{}, false, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			u, err := s.Get(ctx, PlaceholderID)
			return u, true, err
		}
	}
	u, err := s.Create(ctx, username, display, hash, RoleAdmin)
	return u, false, err
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ------------------------------------------------------------ accounts --

// MemberRole is the user's role in the account, "" if not a member.
func (s Store) MemberRole(ctx context.Context, accountID int64, userID string) (string, error) {
	var role string
	err := s.DB.QueryRowContext(ctx, `SELECT role FROM account_members WHERE account_id = ? AND user_id = ?`,
		accountID, userID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return role, err
}

// Accounts lists the accounts a user belongs to.
func (s Store) Accounts(ctx context.Context, userID string) ([]Account, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT a.id, a.name, m.role,
		(SELECT COUNT(*) FROM account_members x WHERE x.account_id = a.id),
		(SELECT COUNT(*) FROM receipts r WHERE r.account_id = a.id AND r.deleted_at IS NULL)
		FROM accounts a JOIN account_members m ON m.account_id = a.id AND m.user_id = ?
		ORDER BY a.name`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Account{}
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.Name, &a.MyRole, &a.Members, &a.Receipts); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// CreateAccount makes an account with its creator as owner.
func (s Store) CreateAccount(ctx context.Context, name, ownerID string) (Account, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Account{}, err
	}
	defer tx.Rollback()
	now := ts(s.now())
	res, err := tx.ExecContext(ctx, `INSERT INTO accounts (name, created_by, created_at) VALUES (?, ?, ?)`, name, ownerID, now)
	if err != nil {
		return Account{}, err
	}
	id, _ := res.LastInsertId()
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_members (account_id, user_id, role, added_at) VALUES (?, ?, 'owner', ?)`,
		id, ownerID, now); err != nil {
		return Account{}, err
	}
	return Account{ID: id, Name: name, MyRole: Owner, Members: 1}, tx.Commit()
}

func (s Store) RenameAccount(ctx context.Context, id int64, name string) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE accounts SET name = ? WHERE id = ?`, name, id)
	return err
}

func (s Store) Members(ctx context.Context, accountID int64) ([]Member, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT u.id, u.username, u.display_name, m.role FROM account_members m
		JOIN users u ON u.id = m.user_id WHERE m.account_id = ? ORDER BY u.username`, accountID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		if err := rows.Scan(&m.UserID, &m.Username, &m.DisplayName, &m.Role); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SetMember adds a member or changes their role, keeping at least one owner.
func (s Store) SetMember(ctx context.Context, accountID int64, userID, role string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO account_members (account_id, user_id, role, added_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(account_id, user_id) DO UPDATE SET role = excluded.role`, accountID, userID, role, ts(s.now())); err != nil {
		return err
	}
	if err := ownerCheck(ctx, tx, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

// RemoveMember takes someone out of an account, keeping at least one owner.
func (s Store) RemoveMember(ctx context.Context, accountID int64, userID string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `DELETE FROM account_members WHERE account_id = ? AND user_id = ?`, accountID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if err := ownerCheck(ctx, tx, accountID); err != nil {
		return err
	}
	return tx.Commit()
}

func ownerCheck(ctx context.Context, tx *sql.Tx, accountID int64) error {
	var owners int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_members WHERE account_id = ? AND role = 'owner'`,
		accountID).Scan(&owners); err != nil {
		return err
	}
	if owners == 0 {
		return ErrLastOwner
	}
	return nil
}
