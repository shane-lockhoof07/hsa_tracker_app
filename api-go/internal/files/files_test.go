package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveRefusesEscapes(t *testing.T) {
	s := Store{Root: t.TempDir()}
	for _, bad := range []string{"", "/etc/passwd", "../x", "unused/../../x", `unused\..\x`, "..", "."} {
		if _, err := s.Resolve(bad); err == nil {
			t.Errorf("Resolve(%q) should fail", bad)
		}
	}
	got, err := s.Resolve("unused/2026/a.jpg")
	if err != nil || !strings.HasSuffix(filepath.ToSlash(got), "/unused/2026/a.jpg") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestSafeName(t *testing.T) {
	n := SafeName(`..\..\evil name<>.JPG`, ".jpg")
	if strings.ContainsAny(n, `/\<> `) || !strings.HasSuffix(n, "_evil_name.jpg") {
		t.Fatalf("unsafe name %q", n)
	}
	if SafeName("a.png", ".png") == SafeName("a.png", ".png") {
		t.Fatal("names must not collide")
	}
	if !strings.HasSuffix(SafeName("....", ".pdf"), "_receipt.pdf") {
		t.Fatal("empty base falls back to 'receipt'")
	}
}

func TestWriteMoveRemove(t *testing.T) {
	s := Store{Root: t.TempDir()}
	if err := s.Ensure(); err != nil {
		t.Fatal(err)
	}
	rel := Rel(Unused, 2026, "x.png")
	if err := s.Write(rel, []byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(rel, []byte("again")); err == nil {
		t.Fatal("must not overwrite")
	}
	moved, err := s.Move(rel, Used, 2027)
	if err != nil || moved != "used/2027/x.png" {
		t.Fatalf("%q %v", moved, err)
	}
	abs, _ := s.Resolve(moved)
	if b, _ := os.ReadFile(abs); string(b) != "data" {
		t.Fatal("content lost in move")
	}
	if same, _ := s.Move(moved, Used, 2027); same != moved {
		t.Fatal("same-place move is a no-op")
	}
	if err := s.Remove(moved); err != nil {
		t.Fatal(err)
	}
	if BucketFor(true, true) != Deleted || BucketFor(true, false) != Used || BucketFor(false, false) != Unused {
		t.Fatal("bucket rules")
	}
}
