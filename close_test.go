package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func TestClosePull(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for gh is a shell script")
	}
	// A gh that writes down what it is asked, one argument a line, and fails
	// when told to. It is the only thing on PATH, so nothing reaches GitHub.
	bin := t.TempDir()
	asked := filepath.Join(bin, "asked")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + asked + "'\nif [ -n \"$GH_FAILS\" ]; then echo 'GitHub said no' >&2; exit 1; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	store := &Store{dir: t.TempDir()}
	if err := store.saveSnapshot(&Snapshot{OpenPRs: []PR{{Number: 7, CanClose: true}, {Number: 8}}}); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{repo: Repo{Owner: "acme", Name: "app"}, store: store}
	collections := 0
	post := func(s *server, body string) (int, string, []string) {
		t.Helper()
		os.Remove(asked)
		w := httptest.NewRecorder()
		s.closePull(context.Background(), func(*dashboard) { collections++ })(d, w, httptest.NewRequest(http.MethodPost, "/acme/app/api/close", strings.NewReader(body)))
		var answer struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &answer)
		raw, _ := os.ReadFile(asked)
		return w.Code, answer.Error, strings.Fields(strings.ReplaceAll(string(raw), " ", "_"))
	}

	code, _, args := post(&server{}, `{"number":7,"comment":"  Closing as stale.\n"}`)
	if want := []string{"pr", "close", "7", "--repo", "acme/app", "--comment", "Closing_as_stale."}; code != http.StatusNoContent || !reflect.DeepEqual(args, want) || collections != 1 {
		t.Errorf("with a comment: status %d, gh asked %v, %d collections; want 204, %v and one collection", code, args, collections, want)
	}
	code, _, args = post(&server{}, `{"number":7,"comment":" "}`)
	if want := []string{"pr", "close", "7", "--repo", "acme/app"}; code != http.StatusNoContent || !reflect.DeepEqual(args, want) {
		t.Errorf("without a comment: status %d, gh asked %v; want 204 and %v", code, args, want)
	}

	// Everything else is refused before gh is asked, and starts no collection.
	collections = 0
	refused := []struct {
		name   string
		server *server
		body   string
		want   int
	}{
		{"a pull request GitHub does not let the viewer close", &server{}, `{"number":8}`, http.StatusForbidden},
		{"a number the collection does not list as open", &server{}, `{"number":9}`, http.StatusConflict},
		{"no number", &server{}, `{"comment":"x"}`, http.StatusBadRequest},
		{"a body that is not JSON", &server{}, `7`, http.StatusBadRequest},
		{"a comment longer than GitHub takes", &server{}, `{"number":7,"comment":"` + strings.Repeat("é", maxComment+1) + `"}`, http.StatusBadRequest},
		{"--read-only", &server{readOnly: true}, `{"number":7}`, http.StatusForbidden},
	}
	for _, c := range refused {
		if code, message, args := post(c.server, c.body); code != c.want || message == "" || len(args) != 0 {
			t.Errorf("%s: status %d, error %q, gh asked %v; want %d with an error and gh not asked", c.name, code, message, args, c.want)
		}
	}

	// What gh says when it fails reaches the page, and no collection follows.
	t.Setenv("GH_FAILS", "1")
	if code, message, _ := post(&server{}, `{"number":7}`); code != http.StatusBadGateway || !strings.Contains(message, "GitHub said no") || collections != 0 {
		t.Errorf("when gh fails: status %d, error %q, %d collections; want 502 with what gh said and no collection", code, message, collections)
	}
}
