package backup

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hsa-app/internal/db"
	"hsa-app/internal/files"
)

func TestSnapshotsAreConsistentDailyAndPruned(t *testing.T) {
	dir := t.TempDir()
	conn, err := db.Open(filepath.Join(dir, "hsa.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx := context.Background()
	db.Migrate(ctx, conn)
	conn.Exec(`INSERT INTO accounts (id, name, created_at) VALUES (1, 'A', 'x')`)
	day := time.Date(2026, 3, 1, 1, 0, 0, 0, time.UTC)
	s := &Snapshots{DB: conn, Dir: filepath.Join(dir, "_db"), Loc: time.UTC, Hour: 2, Now: func() time.Time { return day }}
	if s.Due() {
		t.Fatal("not before the hour")
	}
	day = day.Add(time.Hour)
	if !s.Due() {
		t.Fatal("due at the hour")
	}
	path, err := s.Take(ctx)
	if err != nil || s.Due() {
		t.Fatalf("%v; and once taken it isn't due again today", err)
	}
	// The snapshot is a working database with the data.
	snap, _ := sql.Open("sqlite", "file:"+path+"?mode=ro")
	var n int
	snap.QueryRow(`SELECT COUNT(*) FROM accounts`).Scan(&n)
	snap.Close()
	if n != 1 {
		t.Fatal("snapshot content")
	}
	for i := 0; i < 20; i++ {
		day = day.Add(24 * time.Hour)
		s.Take(ctx)
	}
	entries, _ := os.ReadDir(s.Dir)
	if len(entries) != Keep {
		t.Fatalf("kept %d", len(entries))
	}

	// Copies before updates are counted apart from the daily ones.
	for _, v := range []string{"v1.8.0", "v1.9.0", "v1.10.0", "v1.11.0", "v1.12.0", "v1.13.0"} {
		day = day.Add(time.Minute)
		s.Tag = "pre-" + v
		p, err := s.Take(ctx)
		if err != nil {
			t.Fatal(err)
		}
		os.Chtimes(p, day, day)
	}
	s.Tag = ""
	day = day.Add(24 * time.Hour)
	s.Take(ctx)
	all, _ := filepath.Glob(filepath.Join(s.Dir, "hsa-*.db"))
	pre, _ := filepath.Glob(filepath.Join(s.Dir, "hsa-pre-*.db"))
	gone, _ := filepath.Glob(filepath.Join(s.Dir, "hsa-pre-v1.8.0-*"))
	if len(pre) != KeepPreUpdate || len(all)-len(pre) != Keep || len(gone) != 0 {
		t.Fatal(all)
	}
	for _, bad := range []string{"v1", "pre-../x", "pre-"} {
		s.Tag = bad
		if _, err := s.Take(ctx); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSniff(t *testing.T) {
	cases := map[string]string{
		"\xff\xd8\xff\xe0rest":         ".jpg",
		"\x89PNG\r\n\x1a\nrest":        ".png",
		"%PDF-1.7":                     ".pdf",
		"RIFF\x00\x00\x00\x00WEBPVP8 ": ".webp",
		"\x00\x00\x00\x18ftypheic....": ".heic",
	}
	for data, want := range cases {
		if ext, _, ok := files.Sniff([]byte(data)); !ok || ext != want {
			t.Errorf("%q: %q %v", data, ext, ok)
		}
	}
	for _, bad := range []string{"MZ\x90", "<svg onload=alert(1)>", "<html>", "", "GIF89a"} {
		if _, _, ok := files.Sniff([]byte(bad)); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}
