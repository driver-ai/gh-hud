package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAdoptOldRoot(t *testing.T) {
	write := func(t *testing.T, dir, text string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, lastFile), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(dir string) string {
		raw, _ := os.ReadFile(filepath.Join(dir, lastFile))
		return string(raw)
	}

	t.Run("the old folder takes the new name", func(t *testing.T) {
		base := t.TempDir()
		old, dir := filepath.Join(base, oldRootName), filepath.Join(base, rootName)
		write(t, old, "owner/before")
		adoptOldRoot(old, dir)
		if got := read(dir); got != "owner/before" {
			t.Errorf("new folder holds %q, want what the old one held", got)
		}
		if _, err := os.Lstat(old); !os.IsNotExist(err) {
			t.Errorf("the old folder is still there: %v", err)
		}
	})

	t.Run("a folder already under the new name is kept", func(t *testing.T) {
		base := t.TempDir()
		old, dir := filepath.Join(base, oldRootName), filepath.Join(base, rootName)
		write(t, old, "owner/before")
		write(t, dir, "owner/after")
		adoptOldRoot(old, dir)
		if got := read(dir); got != "owner/after" {
			t.Errorf("new folder holds %q, want it untouched", got)
		}
		if got := read(old); got != "owner/before" {
			t.Errorf("old folder holds %q, want it untouched", got)
		}
	})

	t.Run("with neither, none is made", func(t *testing.T) {
		base := t.TempDir()
		dir := filepath.Join(base, rootName)
		adoptOldRoot(filepath.Join(base, oldRootName), dir)
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Errorf("a folder was made: %v", err)
		}
	})
}
