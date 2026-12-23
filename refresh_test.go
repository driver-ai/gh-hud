package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Refreshing the notifications replaces them and nothing else, in a
// repository's snapshot and in the view of all repositories.
func TestRefreshNotifications(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for gh is a shell script")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	signedInAs(t, "dana-o")
	// A gh that has one notification, or fails when told to. It is the only
	// thing on PATH, so nothing reaches GitHub.
	bin := t.TempDir()
	script := `#!/bin/sh
if [ -n "$GH_FAILS" ]; then echo 'GitHub said no' >&2; exit 1; fi
echo '[{"id":"2","reason":"mention","unread":true,"updated_at":"2026-03-02T10:00:00Z","subject":{"title":"Retry limit","type":"Discussion"},"repository":{"full_name":"acme/billing"}}]'
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	const at = "2026-03-02T09:00:00Z"
	viewer := Viewer{Login: "dana-o"}
	old := Notification{ID: "1", Reason: "subscribed", UpdatedAt: at}
	store := &Store{dir: t.TempDir()}
	one := &dashboard{repo: Repo{Owner: "acme", Name: "billing"}, store: store}
	all := &dashboard{all: true}
	post := func(d *dashboard) int {
		w := httptest.NewRecorder()
		d.refreshNotifications(w, httptest.NewRequest(http.MethodPost, "/api/sync/notifications", nil))
		return w.Code
	}

	if code := post(one); code != http.StatusConflict {
		t.Errorf("with no snapshot: status %d, want 409", code)
	}
	if err := store.saveSnapshot(&Snapshot{GeneratedAt: at, Revision: 3, Viewer: viewer, OpenPRs: []PR{{Number: 7}}, Notifications: []Notification{old}}); err != nil {
		t.Fatal(err)
	}
	if err := saveAll(&AllSnapshot{GeneratedAt: at, Revision: 3, Viewer: viewer, PRsAsOf: at, NotificationsAsOf: at,
		PRs: []AllPR{{Repo: "acme/billing"}}, Notifications: []AllNotification{{Repo: "acme/billing", Notification: old}}}); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GH_FAILS", "1")
	if code := post(one); code != http.StatusBadGateway {
		t.Errorf("when GitHub fails: status %d, want 502", code)
	}
	if got := store.snapshot(); got.Revision != 3 || got.Notifications[0].ID != "1" {
		t.Errorf("a failed refresh changed the snapshot: %+v", got)
	}

	t.Setenv("GH_FAILS", "")
	if code := post(one); code != http.StatusNoContent {
		t.Fatalf("a repository: status %d, want 204", code)
	}
	if got := store.snapshot(); got.GeneratedAt != at || got.Revision != 4 || len(got.OpenPRs) != 1 || len(got.Notifications) != 1 || got.Notifications[0].ID != "2" {
		t.Errorf("a repository: got %+v, want only the notifications replaced and the next revision", got)
	}
	if code := post(all); code != http.StatusNoContent {
		t.Fatalf("all repositories: status %d, want 204", code)
	}
	if got := loadAll(); got.GeneratedAt != at || got.PRsAsOf != at || got.NotificationsAsOf == at || got.Revision != 4 || len(got.PRs) != 1 ||
		len(got.Notifications) != 1 || got.Notifications[0].ID != "2" || got.Notifications[0].Repo != "acme/billing" {
		t.Errorf("all repositories: got %+v, want only the notifications replaced and the next revision", got)
	}
}
