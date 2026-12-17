package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTooLarge(t *testing.T) {
	for said, want := range map[string]bool{
		"gh pr diff 12: could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of lines (20000)": true,
		"gh pr diff 12: could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of files (300)":   true,
		"gh pr diff 12: HTTP 404: Not Found": false,
	} {
		if got := tooLarge(errors.New(said)); got != want {
			t.Errorf("%q: %v, want %v", said, got, want)
		}
	}
}

// gitDiff is run against a repository on this machine, served the way a
// host serves one: it must hand over two commits without their files and
// then the files the diff asks for.
func TestGitDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	origin := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = origin
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=Dana Okafor", "GIT_AUTHOR_EMAIL=dana@example.com", "GIT_COMMITTER_NAME=Dana Okafor", "GIT_COMMITTER_EMAIL=dana@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(origin, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--quiet", "--initial-branch=main")
	git("config", "uploadpack.allowFilter", "true")
	git("config", "uploadpack.allowAnySHA1InWant", "true")
	write("app/invoices/row.tsx", "export function Row() {\n  return <span>Payment Failed</span>;\n}\n")
	write("app/invoices/untouched.tsx", "export const untouched = true;\n")
	write("jobs/old_name.py", "def retry():\n    attempts = 3\n    return attempts\n")
	git("add", ".")
	git("commit", "--quiet", "-m", "start")
	from := git("rev-parse", "HEAD")
	write("app/invoices/row.tsx", "export function Row() {\n  return <span>Payment failed</span>;\n}\n")
	git("mv", "jobs/old_name.py", "jobs/retry_payment.py")
	write("app/invoices/banner.tsx", "export const text = 'Retry all';\n")
	git("add", ".")
	git("commit", "--quiet", "-m", "change")
	to := git("rev-parse", "HEAD")

	dir := t.TempDir()
	diff, err := gitDiff(context.Background(), "file://"+origin, dir, from, to)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]pullFile{}
	for _, file := range parseDiff(diff) {
		byPath[file.Path] = file
	}
	if len(byPath) != 3 {
		t.Fatalf("%d files, want 3:\n%s", len(byPath), diff)
	}
	if row := byPath["app/invoices/row.tsx"]; row.Status != "modified" || row.Additions != 1 || row.Deletions != 1 {
		t.Errorf("row.tsx: %+v", row)
	}
	if banner := byPath["app/invoices/banner.tsx"]; banner.Status != "added" || banner.Additions != 1 {
		t.Errorf("banner.tsx: %+v", banner)
	}
	if moved := byPath["jobs/retry_payment.py"]; moved.Status != "renamed" || moved.From != "jobs/old_name.py" {
		t.Errorf("retry_payment.py: %+v", moved)
	}
	// What is kept of a pull request is its diff, not a copy of the repository.
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Errorf("the copy was left behind: %v", left)
	}
}
