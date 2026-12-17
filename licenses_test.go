package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The notices name the version of each module they are for, so one that was
// updated or removed without them shows here.
func TestNoticesMatchTheModules(t *testing.T) {
	raw, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	noticed := map[string]bool{}
	for _, found := range regexp.MustCompile(`(?m)^## (\S+) (v\S+)$`).FindAllStringSubmatch(notices, -1) {
		noticed[found[1]] = true
		if !strings.Contains(string(raw), found[1]+" "+found[2]) {
			t.Errorf("THIRD_PARTY_NOTICES.md has %s %s, and go.mod does not", found[1], found[2])
		}
	}
	for _, found := range regexp.MustCompile(`(?m)^\s*(?:require )?([a-z]+\.[a-z]+/\S+) v\S+`).FindAllStringSubmatch(string(raw), -1) {
		if !noticed[found[1]] {
			t.Errorf("THIRD_PARTY_NOTICES.md does not have %s", found[1])
		}
	}
	if !strings.HasPrefix(license, "MIT License") {
		t.Error("the license is not in the binary")
	}
}
