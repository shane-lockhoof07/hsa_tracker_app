package db

import (
	"context"
	"path/filepath"
	"testing"
)

func TestMigrationsApplyOnceAndInOrder(t *testing.T) {
	ctx := context.Background()
	conn, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ms, err := Migrations()
	if err != nil || len(ms) == 0 {
		t.Fatal(err)
	}
	if applied, err := MigrateTo(ctx, conn, 1); err != nil || len(applied) != 1 {
		t.Fatalf("%v %v", applied, err)
	}
	if v, _ := Version(ctx, conn); v != 1 {
		t.Fatalf("version %d", v)
	}
	if _, err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	again, err := Migrate(ctx, conn)
	if err != nil || len(again) != 0 {
		t.Fatalf("second run applied %v (%v)", again, err)
	}
	if v, _ := Version(ctx, conn); v != len(ms) {
		t.Fatalf("version %d, want %d", v, len(ms))
	}
	var mode string
	conn.QueryRow("PRAGMA journal_mode").Scan(&mode)
	var fk int
	conn.QueryRow("PRAGMA foreign_keys").Scan(&fk)
	if mode != "wal" || fk != 1 {
		t.Fatalf("journal_mode=%s foreign_keys=%d", mode, fk)
	}
}

func TestRefusesADatabaseFromANewerBuild(t *testing.T) {
	ctx := context.Background()
	conn, _ := Open(filepath.Join(t.TempDir(), "t.db"))
	defer conn.Close()
	Migrate(ctx, conn)
	conn.Exec(`INSERT INTO schema_migrations VALUES (999, 'future', 'x')`)
	if _, err := Migrate(ctx, conn); err == nil {
		t.Fatal("must refuse")
	}
}

func TestSchemaRejectsBadRows(t *testing.T) {
	conn, _ := Open(filepath.Join(t.TempDir(), "t.db"))
	defer conn.Close()
	Migrate(context.Background(), conn)
	bad := []string{
		`INSERT INTO receipts (user_id, total_cents, date, hsa_status, created_at) VALUES ('u', -1, '2026-01-01', 'Yes', 'x')`,
		`INSERT INTO receipts (user_id, total_cents, date, hsa_status, created_at) VALUES ('u', 1, '01/01/2026', 'Yes', 'x')`,
		`INSERT INTO receipts (user_id, total_cents, date, hsa_status, created_at) VALUES ('u', 1, '2026-01-01', 'Maybe', 'x')`,
	}
	for _, q := range bad {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("accepted: %s", q)
		}
	}
}
