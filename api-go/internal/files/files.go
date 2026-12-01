// Package files stores receipt images under one root directory.
//
// Layout: <root>/<bucket>/<year>/<name>, bucket = unused | used | deleted.
// The nightly encrypted backup mirrors this tree, so a receipt's status is
// visible in the backup itself. The database stores the path *relative* to
// the root; every access goes through Resolve, which refuses anything that
// would leave the root.
package files

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	Unused  = "unused"
	Used    = "used"
	Deleted = "deleted"
)

// BucketFor: deletion wins over used.
func BucketFor(used, deleted bool) string {
	switch {
	case deleted:
		return Deleted
	case used:
		return Used
	default:
		return Unused
	}
}

var ErrOutsideRoot = errors.New("path escapes the receipt root")

// Store is the receipt root.
type Store struct{ Root string }

// Ensure creates the bucket directories.
func (s Store) Ensure() error {
	for _, b := range []string{Unused, Used, Deleted} {
		if err := os.MkdirAll(filepath.Join(s.Root, b), 0o750); err != nil {
			return err
		}
	}
	return nil
}

// Resolve turns a stored relative path into an absolute one inside the root.
func (s Store) Resolve(rel string) (string, error) {
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.Contains(rel, `\`) || strings.Contains(rel, ":") {
		return "", ErrOutsideRoot
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return "", ErrOutsideRoot
	}
	root, err := filepath.Abs(s.Root)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(root, clean)
	if !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return "", ErrOutsideRoot
	}
	return abs, nil
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// SafeName makes an uploaded file name safe to store: no directories, no odd
// characters, a random prefix so two uploads never collide, and the extension
// kept (lower-cased) because the file server uses it for the content type.
func SafeName(original, ext string) string {
	base := filepath.Base(strings.ReplaceAll(original, `\`, "/"))
	base = strings.TrimSuffix(base, filepath.Ext(base))
	base = strings.Trim(unsafeChars.ReplaceAllString(base, "_"), "._-")
	if len(base) > 60 {
		base = base[:60]
	}
	if base == "" {
		base = "receipt"
	}
	var b [6]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:]) + "_" + base + ext
}

// Rel builds the relative path for a file in a bucket and year.
func Rel(bucket string, year int, name string) string {
	return fmt.Sprintf("%s/%d/%s", bucket, year, name)
}

// Write stores data at rel atomically (temp file + rename) and refuses to
// overwrite an existing file.
func (s Store) Write(rel string, data []byte) error {
	abs, err := s.Resolve(rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
		return err
	}
	if _, err := os.Stat(abs); err == nil {
		return fmt.Errorf("%s already exists", rel)
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), ".upload-*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	serr := tmp.Sync()
	cerr := tmp.Close()
	if werr != nil || serr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return errors.Join(werr, serr, cerr)
	}
	if err := os.Rename(tmp.Name(), abs); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// Remove deletes the file at rel (used only to undo a failed upload).
func (s Store) Remove(rel string) error {
	abs, err := s.Resolve(rel)
	if err != nil {
		return err
	}
	return os.Remove(abs)
}

// Move moves the file at rel into bucket/year, keeping its name, and returns
// the new relative path. Same path: no-op.
func (s Store) Move(rel, bucket string, year int) (string, error) {
	newRel := Rel(bucket, year, filepath.Base(filepath.FromSlash(rel)))
	if newRel == rel {
		return rel, nil
	}
	from, err := s.Resolve(rel)
	if err != nil {
		return "", err
	}
	to, err := s.Resolve(newRel)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
		return "", err
	}
	if err := os.Rename(from, to); err == nil {
		return newRel, nil
	}
	// Different filesystems: copy, sync, then remove the original.
	if err := copyFile(from, to); err != nil {
		os.Remove(to)
		return "", err
	}
	if err := os.Remove(from); err != nil {
		return newRel, fmt.Errorf("copied but could not remove the original: %w", err)
	}
	return newRel, nil
}

func copyFile(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		return err
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		return err
	}
	return dst.Close()
}
