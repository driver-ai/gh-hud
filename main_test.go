package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

// printed is what a command writes to the terminal.
func printed(t *testing.T, args ...string) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	terminal := os.Stdout
	os.Stdout = write
	err = runCommand(args)
	os.Stdout = terminal
	write.Close()
	if err != nil {
		t.Fatalf("%q: %v", args, err)
	}
	raw, _ := io.ReadAll(read)
	return string(raw)
}

func TestVersionIsACommandAndAFlag(t *testing.T) {
	for _, args := range [][]string{{"version"}, {"--version"}, {"sync", "--version"}} {
		if got := printed(t, args...); got != version+"\n" {
			t.Errorf("gh hud %q printed %q", args, got)
		}
	}
}

func TestAutoBriefingGoesWithTheDashboard(t *testing.T) {
	for _, command := range []string{"mcp", "digest", "sync", "linear"} {
		if err := runCommand([]string{command, "--auto-briefing"}); err == nil || !strings.Contains(err.Error(), "--auto-briefing goes with the dashboard") {
			t.Errorf("gh hud %s --auto-briefing: %v, want it refused", command, err)
		}
	}
}
