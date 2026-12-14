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

// After a failed update the previous version runs on the newer database.
func TestRunsOnADatabaseFromANewerBuild(t *testing.T) {
	ctx := context.Background()
	conn, _ := Open(filepath.Join(t.TempDir(), "t.db"))
	defer conn.Close()
	Migrate(ctx, conn)
	conn.Exec(`INSERT INTO schema_migrations VALUES (999, 'future', 'x')`)
	if applied, err := Migrate(ctx, conn); err != nil || len(applied) != 0 {
		t.Fatal(applied, err)
	}
	if newer, err := Newer(ctx, conn); !newer || err != nil {
		t.Fatal(newer, err)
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

// 0005 rebuilds ai_providers to allow model_hub. Routes and calls point at
// providers with ON DELETE SET NULL: the rebuild must not unset them.
func TestModelHubMigrationKeepsProviderLinks(t *testing.T) {
	ctx := context.Background()
	conn, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := MigrateTo(ctx, conn, 4); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO ai_providers (id, name, kind, api_key_ciphertext, key_last4, created_at, updated_at)
			VALUES (7, 'Anthropic', 'anthropic', 'v1:sealed', 'abcd', 'x', 'x')`,
		`INSERT INTO ai_providers (id, name, kind, base_url, created_at, updated_at)
			VALUES (9, 'LAN', 'openai_compatible', 'http://h/v1', 'x', 'x')`,
		`INSERT INTO ai_routes (route, policy, fast_provider_id, strong_provider_id, updated_at)
			VALUES ('read_receipt', 'fast_then_refine', 7, 9, 'x')`,
		`INSERT INTO ai_calls (at, route, tier, provider_id, provider_kind, model, ok)
			VALUES ('x', 'read_receipt', 'fast', 7, 'anthropic', 'm', 1)`,
	} {
		if _, err := conn.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Migrate(ctx, conn); err != nil {
		t.Fatal(err)
	}
	var fast, strong, call int
	var sealed string
	conn.QueryRow(`SELECT fast_provider_id, strong_provider_id FROM ai_routes`).Scan(&fast, &strong)
	conn.QueryRow(`SELECT provider_id FROM ai_calls`).Scan(&call)
	conn.QueryRow(`SELECT api_key_ciphertext FROM ai_providers WHERE id = 7`).Scan(&sealed)
	if fast != 7 || strong != 9 || call != 7 || sealed != "v1:sealed" {
		t.Fatalf("links lost: fast=%d strong=%d call=%d key=%q", fast, strong, call, sealed)
	}
	if _, err := conn.Exec(`INSERT INTO ai_providers (name, kind, created_at, updated_at) VALUES ('GPU', 'model_hub', 'x', 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(`INSERT INTO ai_providers (name, kind, created_at, updated_at) VALUES ('X', 'gpt', 'x', 'x')`); err == nil {
		t.Fatal("unknown kinds are still refused")
	}
	// Deleting a provider still unsets the routes that used it.
	if _, err := conn.Exec(`DELETE FROM ai_providers WHERE id = 9`); err != nil {
		t.Fatal(err)
	}
	var gone *int
	conn.QueryRow(`SELECT strong_provider_id FROM ai_routes`).Scan(&gone)
	if gone != nil {
		t.Fatal("the foreign key no longer points at ai_providers")
	}
	var fkErrors int
	rows, _ := conn.Query(`PRAGMA foreign_key_check`)
	for rows.Next() {
		fkErrors++
	}
	rows.Close()
	if fkErrors != 0 {
		t.Fatalf("%d foreign key violations", fkErrors)
	}
}
