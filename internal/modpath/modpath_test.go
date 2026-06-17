package modpath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestReadPath(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(p, []byte("// header\n\nmodule example.com/foo\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadPath(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != "example.com/foo" {
		t.Errorf("got %q, want %q", got, "example.com/foo")
	}
}

func TestReadPath_NoModule(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "go.mod")
	if err := os.WriteFile(p, []byte("go 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPath(p); err == nil {
		t.Fatal("expected error when first decl isn't module")
	}
}

func TestFind_WalksUp(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module testmod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gotRoot, gotMod, err := Find(nested)
	if err != nil {
		t.Fatal(err)
	}
	if gotMod != "testmod" {
		t.Errorf("module = %q, want testmod", gotMod)
	}
	rootResolved, _ := filepath.EvalSymlinks(root)
	gotResolved, _ := filepath.EvalSymlinks(gotRoot)
	if gotResolved != rootResolved {
		t.Errorf("root = %q, want %q", gotResolved, rootResolved)
	}
}

func TestFind_ErrorWithoutGoMod(t *testing.T) {
	if _, _, err := Find(t.TempDir()); err == nil {
		t.Fatal("expected error when no go.mod present")
	} else if !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}
