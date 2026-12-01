package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"hsa-app/internal/db"
	"hsa-app/internal/files"
	"hsa-app/internal/store"
)

func TestExportLabels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DB_PATH", filepath.Join(dir, "hsa.db"))
	t.Setenv("HSA_DIR", filepath.Join(dir, "receipts"))
	ctx := context.Background()
	conn, err := db.Open(dbPath())
	if err != nil {
		t.Fatal(err)
	}
	db.Migrate(ctx, conn)
	conn.Exec(`INSERT INTO accounts (id, name, created_at) VALUES (7, 'A', 'x')`)
	fs := files.Store{Root: os.Getenv("HSA_DIR")}
	fs.Write("unused/2026/r.png", []byte("PNGDATA"))
	st := store.Store{DB: conn}
	rec := store.Receipt{AccountID: 7, Vendor: "CVS", Total: 1234, Date: "2026-03-15", Status: "Yes", ImagePath: "unused/2026/r.png"}
	st.Create(ctx, &rec)
	ext := store.Extraction{ReceiptID: rec.ID, Tier: "fast", ProviderKind: "anthropic", Model: "m",
		Result: store.Reading{Vendor: "CV5", Total: 12.34, Status: "Yes"}}
	st.AddExtraction(ctx, &ext)
	st.AddLabel(ctx, store.Label{ReceiptID: rec.ID, ExtractionID: &ext.ID, Kind: "corrected", Field: "vendor", Before: "CV5", After: "CVS"})
	conn.Close()

	out := filepath.Join(dir, "export")
	if err := exportLabels([]string{"--out", out}); err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(filepath.Join(out, "labels.jsonl"))
	defer f.Close()
	sc := bufio.NewScanner(f)
	var lines []map[string]any
	for sc.Scan() {
		var m map[string]any
		json.Unmarshal(sc.Bytes(), &m)
		lines = append(lines, m)
	}
	if len(lines) != 1 || lines[0]["image"] == "" {
		t.Fatalf("%v", lines)
	}
	if b, _ := os.ReadFile(filepath.Join(out, lines[0]["image"].(string))); string(b) != "PNGDATA" {
		t.Fatal("image copied")
	}
	if err := exportLabels([]string{"--out", out}); err == nil {
		t.Fatal("refuses to overwrite an export")
	}
}
