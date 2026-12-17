package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

// signedInAs makes login the account gh is taken to sign in with.
func signedInAs(t *testing.T, login string) {
	t.Helper()
	viewerMemo.Lock()
	defer viewerMemo.Unlock()
	user, at, token, current, currentAt := viewerMemo.user, viewerMemo.at, viewerMemo.token, viewerMemo.current, viewerMemo.currentAt
	viewerMemo.user, viewerMemo.at, viewerMemo.token = ghUser{Login: login}, time.Now(), "test"
	viewerMemo.current, viewerMemo.currentAt = "test", time.Now().Add(time.Hour)
	t.Cleanup(func() {
		viewerMemo.Lock()
		defer viewerMemo.Unlock()
		viewerMemo.user, viewerMemo.at, viewerMemo.token, viewerMemo.current, viewerMemo.currentAt = user, at, token, current, currentAt
	})
}

func saved(t *testing.T, repo Repo, number int, viewer, at, head string) *Store {
	t.Helper()
	home, err := openStore(repo)
	if err != nil {
		t.Fatal(err)
	}
	store, err := home.pullStore(number)
	if err != nil {
		t.Fatal(err)
	}
	tour := tourOf()
	tour.Scenes[0].Ask = "Is this meant?"
	put(t, store, "walkthrough.json", storedWalkthrough{WrittenAt: at, Viewer: viewer, Number: number, HeadSHA: "abc", Tour: tour})
	put(t, store, "pull.json", Pull{Repo: repo.Slug(), Number: number, Title: "Retry failed payments", State: "MERGED", HeadSHA: head})
	return store
}

func put(t *testing.T, store *Store, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err == nil {
		err = store.write(name, raw)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestWalkthroughsAreListed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	signedInAs(t, "ada")
	billing, web := Repo{Owner: "Acme", Name: "Billing"}, Repo{Owner: "acme", Name: "web"}
	saved(t, billing, 7, "ada", "2026-03-04T09:30:00Z", "abc")
	moved := saved(t, billing, 9, "ada", "2026-03-06T09:30:00Z", "def")
	saved(t, billing, 8, "grace", "2026-03-05T09:30:00Z", "abc")
	saved(t, web, 3, "ada", "2026-03-05T09:30:00Z", "abc")
	// A pull request whose page was opened has a folder and no walkthrough.
	if _, err := storeOf(billing).pullStore(11); err != nil {
		t.Fatal(err)
	}

	numbers := func(d *dashboard) (out []int) {
		for _, walk := range d.viewersWalks(context.Background()) {
			out = append(out, walk.Number)
		}
		return out
	}
	same := func(got []int, want ...int) {
		t.Helper()
		a, _ := json.Marshal(got)
		b, _ := json.Marshal(want)
		if string(a) != string(b) {
			t.Errorf("listed %s, want %s", a, b)
		}
	}
	one := &dashboard{repo: billing, store: storeOf(billing)}
	same(numbers(one), 9, 7)
	same(numbers(&dashboard{all: true}), 9, 3, 7)

	walks := one.viewersWalks(context.Background())
	want := listedWalk{Repo: "Acme/Billing", Number: 7, Title: "Retry failed payments", State: "MERGED", WrittenAt: "2026-03-04T09:30:00Z", HeadSHA: "abc", Scenes: 5, Asks: 1, viewer: "ada"}
	if walks[1] != want {
		t.Errorf("listed %+v\nwant   %+v", walks[1], want)
	}
	if !walks[0].Moved {
		t.Error("a pull request with a later head is not marked as moved")
	}
	// One made again is read again.
	put(t, moved, "walkthrough.json", storedWalkthrough{WrittenAt: "2026-03-07T09:30:00Z", Viewer: "ada", Number: 9, HeadSHA: "def", Tour: tourOf()})
	if again := one.viewersWalks(context.Background())[0]; again.Moved || again.Asks != 0 || again.WrittenAt != "2026-03-07T09:30:00Z" {
		t.Errorf("after making it again: %+v", again)
	}
	// None is an empty list, not null.
	if raw, _ := json.Marshal((&dashboard{repo: web, store: &Store{dir: t.TempDir()}}).viewersWalks(context.Background())); string(raw) != "[]" {
		t.Errorf("none listed as %s", raw)
	}
}
