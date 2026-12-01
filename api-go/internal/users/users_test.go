package users

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"hsa-app/internal/db"
)

func open(t *testing.T) *sql.DB {
	conn, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// A database migrated from Postgres: its receipts end up in one account
// owned by the placeholder, which create-admin then claims.
func TestExistingReceiptsAreClaimed(t *testing.T) {
	ctx := context.Background()
	conn := open(t)
	if _, err := db.MigrateTo(ctx, conn, 1); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if _, err := conn.Exec(`INSERT INTO receipts (user_id, total_cents, date, hsa_status, created_at)
			VALUES ('household', 100, '2026-01-01', 'Yes', '2026-01-01T00:00:00Z')`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var n, locked int
	conn.QueryRow(`SELECT COUNT(*) FROM receipts WHERE account_id = 1 AND uploaded_by = ?`, PlaceholderID).Scan(&n)
	if n != 3 {
		t.Fatalf("receipts moved into account 1: %d", n)
	}
	// Receipts from before the overnight pass existed were checked by a person
	// long ago: migration 0004 locks them so no refine rewrites them.
	conn.QueryRow(`SELECT COUNT(*) FROM receipts WHERE locked_at IS NOT NULL`).Scan(&locked)
	if locked != 3 {
		t.Fatalf("migrated receipts locked: %d", locked)
	}
	s := Store{DB: conn}
	u, claimed, err := s.Claim(ctx, "Alice", "Alice", "$argon2id$hash")
	if err != nil || !claimed || u.ID != PlaceholderID || u.Username != "alice" || !u.Active {
		t.Fatalf("%+v %v %v", u, claimed, err)
	}
	accts, _ := s.Accounts(ctx, u.ID)
	if len(accts) != 1 || accts[0].Name != "Household HSA" || accts[0].MyRole != Owner || accts[0].Receipts != 3 {
		t.Fatalf("%+v", accts)
	}
	// A second create-admin makes a new admin; the claim happens once.
	u2, claimed, err := s.Claim(ctx, "second", "Second", "$argon2id$hash")
	if err != nil || claimed || u2.ID == PlaceholderID {
		t.Fatalf("%+v %v %v", u2, claimed, err)
	}
}

// A fresh install: no receipts, so no account; the first admin is new.
func TestFreshInstall(t *testing.T) {
	ctx := context.Background()
	conn := open(t)
	db.Migrate(ctx, conn)
	var n int
	conn.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&n)
	if n != 0 {
		t.Fatal("no account on a fresh install")
	}
	s := Store{DB: conn}
	if list, _ := s.List(ctx); len(list) != 0 {
		t.Fatalf("the unclaimed placeholder is never listed: %+v", list)
	}
	// The placeholder exists but owns nothing; claiming it keeps one code path.
	u, _, err := s.Claim(ctx, "alice", "Alice", "$argon2id$hash")
	if err != nil || u.Username != "alice" || u.Role != RoleAdmin || u.Unclaimed() {
		t.Fatalf("%+v %v", u, err)
	}
	// Once claimed it is an ordinary admin: listed and manageable.
	if list, _ := s.List(ctx); len(list) != 1 || list[0].Username != "alice" {
		t.Fatalf("%+v", list)
	}
}

func TestUsernames(t *testing.T) {
	for _, ok := range []string{"al", "alice", "a.b-c_d", "user42"} {
		if !ValidUsername(ok) {
			t.Errorf("%q should be valid", ok)
		}
	}
	for _, bad := range []string{"", "a", "Alice", "-x", "x y", "__unclaimed__", "a/b", "abcdefghijklmnopqrstuvwxyz0123456"} {
		if ValidUsername(bad) {
			t.Errorf("%q should be invalid", bad)
		}
	}
}
