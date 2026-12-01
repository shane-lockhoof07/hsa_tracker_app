// Package backup writes a consistent copy of the database every day into the
// receipt root (<root>/_db/hsa-YYYY-MM-DD.db), where the existing encrypted
// offsite sync picks it up with the receipts. One backup path for both.
package backup

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const Keep = 14

type Snapshots struct {
	DB   *sql.DB
	Dir  string // <receipt root>/_db
	Loc  *time.Location
	Hour int // local hour after which today's copy is taken
	Log  *slog.Logger
	Now  func() time.Time
}

func (s *Snapshots) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func name(day time.Time) string { return "hsa-" + day.Format("2006-01-02") + ".db" }

// Due reports whether today's snapshot should be taken now.
func (s *Snapshots) Due() bool {
	local := s.now().In(s.Loc)
	if local.Hour() < s.Hour {
		return false
	}
	_, err := os.Stat(filepath.Join(s.Dir, name(local)))
	return os.IsNotExist(err)
}

// Take writes today's snapshot with VACUUM INTO, which reads a consistent
// view while the app keeps running (unlike copying the file, which can catch
// it mid-write), then keeps the newest Keep.
func (s *Snapshots) Take(ctx context.Context) (string, error) {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return "", err
	}
	day := s.now().In(s.Loc)
	final := filepath.Join(s.Dir, name(day))
	tmp := final + ".partial"
	os.Remove(tmp)
	if _, err := s.DB.ExecContext(ctx, `VACUUM INTO ?`, tmp); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("snapshot: %w", err)
	}
	if err := os.Rename(tmp, final); err != nil {
		return "", err
	}
	return final, s.prune()
}

func (s *Snapshots) prune() error {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		return err
	}
	var snaps []string
	for _, e := range entries {
		if n := e.Name(); strings.HasPrefix(n, "hsa-") && strings.HasSuffix(n, ".db") {
			snaps = append(snaps, n)
		}
	}
	sort.Strings(snaps) // the date in the name sorts chronologically
	for len(snaps) > Keep {
		os.Remove(filepath.Join(s.Dir, snaps[0]))
		snaps = snaps[1:]
	}
	return nil
}

// Run checks every few minutes and takes the day's snapshot once due.
func (s *Snapshots) Run(ctx context.Context) {
	for {
		if s.Due() {
			if path, err := s.Take(ctx); err != nil {
				s.Log.Error("database snapshot failed", "err", err)
			} else {
				s.Log.Info("database snapshot written", "path", path)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Minute):
		}
	}
}
