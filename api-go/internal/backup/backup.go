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
	"regexp"
	"sort"
	"strings"
	"time"
)

// How many copies stay. The two kinds never push each other out.
const (
	Keep          = 14
	KeepPreUpdate = 5
)

var (
	daily  = regexp.MustCompile(`^hsa-[0-9]{4}-[0-9]{2}-[0-9]{2}\.db$`)
	preTag = regexp.MustCompile(`^pre-[A-Za-z0-9.-]+$`)
)

type Snapshots struct {
	DB   *sql.DB
	Dir  string // <receipt root>/_db
	Loc  *time.Location
	Hour int // local hour after which today's copy is taken
	Log  *slog.Logger
	Now  func() time.Time
	// Tag names the update a copy is made for ("pre-v1.2.0"): the copy is
	// hsa-<tag>-<time>.db instead of the day's.
	Tag string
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
	if s.Tag != "" && !preTag.MatchString(s.Tag) {
		return "", fmt.Errorf("bad BACKUP_TAG %q", s.Tag)
	}
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return "", err
	}
	day := s.now().In(s.Loc)
	final := filepath.Join(s.Dir, name(day))
	if s.Tag != "" {
		final = filepath.Join(s.Dir, "hsa-"+s.Tag+"-"+day.Format("20060102T150405")+".db")
	}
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
	type file struct {
		name string
		at   time.Time
	}
	mine, keep := daily.MatchString, Keep
	if s.Tag != "" {
		mine = func(n string) bool { return strings.HasPrefix(n, "hsa-pre-") && strings.HasSuffix(n, ".db") }
		keep = KeepPreUpdate
	}
	var snaps []file
	for _, e := range entries {
		if !mine(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		snaps = append(snaps, file{e.Name(), info.ModTime()})
	}
	sort.Slice(snaps, func(i, j int) bool {
		if s.Tag == "" { // the date in the name sorts chronologically
			return snaps[i].name > snaps[j].name
		}
		return snaps[i].at.After(snaps[j].at)
	})
	for _, f := range snaps[min(keep, len(snaps)):] {
		os.Remove(filepath.Join(s.Dir, f.name))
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
