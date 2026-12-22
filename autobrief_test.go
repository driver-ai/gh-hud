package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestAutoHeld(t *testing.T) {
	now := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	ago := func(span time.Duration) time.Time { return now.Add(-span) }
	day := func(count int) []time.Time {
		var times []time.Time
		for i := count; i > 0; i-- {
			times = append(times, ago(time.Duration(i)*time.Hour))
		}
		return times
	}
	const settle = 150 * time.Second
	// Due at a collection six minutes ago and again at one a minute ago.
	settled := dueFor{since: ago(6 * time.Minute), latest: ago(time.Minute)}
	inView := ago(5 * time.Second)
	cases := []struct {
		name    string
		due     dueFor
		settle  time.Duration
		seen    time.Time
		started []time.Time
		failed  int
		held    bool
	}{
		{"due at two collections five minutes apart, in view, none before", settled, settle, inView, nil, 0, false},
		{"due once, waiting for the next collection", dueFor{since: ago(time.Minute), latest: ago(time.Minute)}, settle, inView, nil, 0, true},
		{"due again seconds later, as after Refresh", dueFor{since: ago(time.Minute), latest: ago(40 * time.Second)}, settle, inView, nil, 0, true},
		{"due once with no timer to wait for", dueFor{since: ago(time.Minute), latest: ago(time.Minute)}, 0, inView, nil, 0, false},
		{"not due", dueFor{}, settle, inView, nil, 0, true},
		{"not due with no timer", dueFor{}, 0, inView, nil, 0, true},
		{"nobody looking", settled, settle, ago(10 * time.Minute), nil, 0, true},
		{"never looked at", settled, settle, time.Time{}, nil, 0, true},
		{"one ten minutes ago", settled, settle, inView, []time.Time{ago(10 * time.Minute)}, 0, true},
		{"one an hour ago", settled, settle, inView, []time.Time{ago(time.Hour)}, 0, false},
		{"one an hour ago that failed", settled, settle, inView, []time.Time{ago(time.Hour)}, 1, false},
		{"one 50 minutes ago that failed", settled, settle, inView, []time.Time{ago(50 * time.Minute)}, 1, true},
		{"the third failure in a row, three hours ago", settled, settle, inView, []time.Time{ago(5 * time.Hour), ago(4 * time.Hour), ago(3 * time.Hour)}, 3, true},
		{"twelve today", settled, settle, inView, day(autoDaily), 0, true},
		{"twelve, most of them yesterday", settled, settle, inView, append([]time.Time{ago(30 * time.Hour), ago(26 * time.Hour)}, day(autoDaily-2)...), 0, false},
	}
	if wait := cooldownAfter(40); wait != 24*time.Hour {
		t.Errorf("after many failures the wait is %s, want a day at most", wait)
	}
	for _, c := range cases {
		if held := autoHeld(now, c.due, c.settle, c.seen, c.started, cooldownAfter(c.failed)); held != c.held {
			t.Errorf("%s: held is %v, want %v", c.name, held, c.held)
		}
	}
}

// A dashboard of one repository in a folder of the test's, with a snapshot
// in which nothing needs dana-o, who is signed in.
func autoDashboard(t *testing.T, settle time.Duration) (*dashboard, *Snapshot) {
	t.Helper()
	signedInAs(t, "dana-o")
	// Stands in for claude: it exits at once and saves nothing.
	agent, err := exec.LookPath("true")
	if err != nil {
		t.Skip("no true to stand in for the agent")
	}
	store := &Store{dir: t.TempDir()}
	snapshot := &Snapshot{
		Repo: "acme/billing", GeneratedAt: "2026-03-02T10:00:00Z", Viewer: Viewer{Login: "dana-o"}, Branches: Branches{Default: "main"},
		OpenPRs: []PR{{Number: 2, Title: "Retry failed exports", Author: "priya-n", Base: "main", Head: "retry"}},
	}
	if err := store.saveSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{repo: Repo{Owner: "acme", Name: "billing"}, store: store, auto: &autoBriefing{agent: agent, settle: settle}}
	t.Cleanup(func() { waitForBriefing(t, d) })
	return d, snapshot
}

// waitForBriefing waits for a briefing run that was started to end.
func waitForBriefing(t *testing.T, d *dashboard) {
	t.Helper()
	for range 500 {
		d.mu.Lock()
		running := d.briefing
		d.mu.Unlock()
		if !running {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the briefing run did not end")
}

// asksReview makes the snapshot ask dana-o for a review, which alone is
// enough for a new briefing.
func asksReview(t *testing.T, d *dashboard, snapshot *Snapshot) {
	t.Helper()
	snapshot.OpenPRs[0].Requested = []string{"dana-o"}
	if err := d.store.saveSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
}

func TestMovedBy(t *testing.T) {
	ctx := context.Background()

	t.Run("with no briefing, one is due", func(t *testing.T) {
		d, _ := autoDashboard(t, 0)
		if score, why := d.movedBy(ctx); score < driftThreshold || len(why) != 1 {
			t.Errorf("weighs %d for %v, want the threshold for having none", score, why)
		}
	})

	t.Run("a briefing with no facts is taken to be current", func(t *testing.T) {
		d, snapshot := autoDashboard(t, 0)
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T09:00:00Z", Viewer: "dana-o"})
		if score, _ := d.movedBy(ctx); score != 0 {
			t.Errorf("weighs %d, want 0", score)
		}
		if saved := readBriefed(d.store, briefedFile); saved == nil || saved.Briefing != "2026-03-02T09:00:00Z" {
			t.Fatalf("facts saved are %+v, want the snapshot's, for that briefing", saved)
		}
		asksReview(t, d, snapshot)
		if score, _ := d.movedBy(ctx); score < driftThreshold {
			t.Errorf("after a review is asked it weighs %d, want at least %d", score, driftThreshold)
		}
	})

	t.Run("a briefing written by anyone ends the longer wait after failures", func(t *testing.T) {
		d, _ := autoDashboard(t, 0)
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T09:00:00Z", Viewer: "dana-o"})
		d.movedBy(ctx)
		d.auto.ended(errors.New("signed out"))
		d.movedBy(ctx)
		if _, wait := d.auto.begun(time.Now()); wait != 2*autoCooldown {
			t.Fatalf("after a failure and no new briefing the wait is %s, want %s", wait, 2*autoCooldown)
		}
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T11:00:00Z", Viewer: "dana-o"})
		d.movedBy(ctx)
		if _, wait := d.auto.begun(time.Now()); wait != autoCooldown {
			t.Errorf("after a new briefing the wait is %s, want %s", wait, autoCooldown)
		}
	})

	t.Run("facts of an older briefing are not compared with", func(t *testing.T) {
		d, snapshot := autoDashboard(t, 0)
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T09:00:00Z", Viewer: "dana-o"})
		if err := saveBriefed(d.store, briefedFile, "2026-03-01T09:00:00Z", "dana-o", facts{}); err != nil {
			t.Fatal(err)
		}
		asksReview(t, d, snapshot)
		if score, _ := d.movedBy(ctx); score != 0 {
			t.Errorf("weighs %d, want 0: the briefing written since saved no facts", score)
		}
	})
}

func TestAged(t *testing.T) {
	ctx := context.Background()
	d, snapshot := autoDashboard(t, 0)
	// What changed is told without --auto-briefing too.
	d.auto = nil
	const at = "2026-03-02T09:00:00Z"
	if view := d.aged(ctx, ""); view != nil {
		t.Fatalf("with no briefing it tells of %+v, want nothing", view)
	}
	put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T09:00:00Z", Viewer: "dana-o"})
	if view := d.aged(ctx, at); view != nil {
		t.Fatalf("a briefing just written tells of %+v, want nothing", view)
	}
	if saved := readBriefed(d.store, briefedFile); saved != nil {
		t.Fatalf("asking what changed saved facts %+v, want that left to a collection", saved)
	}
	d.collected(ctx)
	asksReview(t, d, snapshot)
	view := d.aged(ctx, at)
	if view == nil || view.Count != 1 || !view.Due || view.Far || len(view.Changes) != 1 || view.Changes[0] != "your review asked on #2" {
		t.Fatalf("after a review is asked it tells of %+v, want that one change, due and not far", view)
	}
	snapshot.Notifications = []Notification{{ID: "n1", Reason: "mention", UpdatedAt: "2026-03-02T10:00:00Z"}}
	if err := d.store.saveSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	if view := d.aged(ctx, at); view == nil || view.Count != 2 || !view.Far {
		t.Errorf("after a mention too it tells of %+v, want two changes and far", view)
	}
	// Kept while the files are as they were, and worked out again once one is written.
	far := d.aged(ctx, at)
	if again := d.aged(ctx, at); again != far {
		t.Error("asked again with nothing written since, it was worked out again")
	}
	snapshot.Notifications = nil
	if err := d.store.saveSnapshot(snapshot); err != nil {
		t.Fatal(err)
	}
	if view := d.aged(ctx, at); view == far || view == nil || view.Count != 1 {
		t.Errorf("after another collection it tells of %+v, want the one change left", view)
	}
}

// The view of all repositories has no store, so its files are found without one.
func TestAgedAll(t *testing.T) {
	ctx := context.Background()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	signedInAs(t, "dana-o")
	root := &Store{dir: rootDir()}
	if err := os.MkdirAll(root.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	const at = "2026-03-02T09:00:00Z"
	snapshot := &AllSnapshot{GeneratedAt: at, PRsAsOf: at, NotificationsAsOf: at, Viewer: Viewer{Login: "dana-o"}}
	if err := saveAll(snapshot); err != nil {
		t.Fatal(err)
	}
	put(t, root, allBriefingFile, storedAllBriefing{WrittenAt: at, Viewer: "dana-o"})
	if err := saveBriefed(root, allBriefedFile, at, "dana-o", allBriefingFacts(snapshot)); err != nil {
		t.Fatal(err)
	}
	d := &dashboard{all: true}
	if view := d.aged(ctx, at); view != nil {
		t.Fatalf("a briefing just written tells of %+v, want nothing", view)
	}
	snapshot.Notifications = []AllNotification{{Repo: "acme/billing", Notification: Notification{ID: "n1", Reason: "mention", UpdatedAt: "2026-03-02T10:00:00Z"}}}
	if err := saveAll(snapshot); err != nil {
		t.Fatal(err)
	}
	if view := d.aged(ctx, at); view == nil || view.Count != 1 {
		t.Errorf("after a mention it tells of %+v, want that one change", view)
	}
}

func TestAutomaticBriefing(t *testing.T) {
	ctx := context.Background()
	briefed := func(t *testing.T, d *dashboard) {
		t.Helper()
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T09:00:00Z", Viewer: "dana-o"})
		if score, _ := d.movedBy(ctx); score != 0 {
			t.Fatalf("a briefing just written weighs %d", score)
		}
	}
	started := func(d *dashboard) int {
		times, _ := d.auto.begun(time.Now())
		return len(times)
	}

	t.Run("starts once it is due, has held and is in view", func(t *testing.T) {
		d, snapshot := autoDashboard(t, time.Millisecond)
		briefed(t, d)
		asksReview(t, d, snapshot)
		d.see(ctx)
		d.collected(ctx)
		if started(d) != 0 {
			t.Fatal("started at the first collection that found it due")
		}
		time.Sleep(5 * time.Millisecond)
		d.collected(ctx)
		if started(d) != 1 {
			t.Fatalf("%d started at the second, want 1", started(d))
		}
		waitForBriefing(t, d)
		d.mu.Lock()
		auto, failed := d.briefAuto, d.briefErr
		d.mu.Unlock()
		if !auto || failed == "" {
			t.Errorf("the stand-in saves nothing: want an automatic run that failed, got auto %v, error %q", auto, failed)
		}
		// It failed, and is as due as before. The cooldown holds the next.
		d.collected(ctx)
		if started(d) != 1 {
			t.Errorf("%d started, want the cooldown to hold the second", started(d))
		}
	})

	t.Run("waits for a page in view", func(t *testing.T) {
		d, snapshot := autoDashboard(t, 0)
		briefed(t, d)
		asksReview(t, d, snapshot)
		d.collected(ctx)
		if started(d) != 0 {
			t.Fatal("started with no page in view")
		}
		d.see(ctx)
		if started(d) != 1 {
			t.Errorf("%d started when a page came into view, want 1", started(d))
		}
	})

	t.Run("is no longer due when the change goes away", func(t *testing.T) {
		d, snapshot := autoDashboard(t, time.Hour)
		briefed(t, d)
		asksReview(t, d, snapshot)
		d.collected(ctx)
		if d.due.since.IsZero() {
			t.Fatal("not due after a review was asked")
		}
		snapshot.OpenPRs[0].Requested = nil
		if err := d.store.saveSnapshot(snapshot); err != nil {
			t.Fatal(err)
		}
		d.collected(ctx)
		if !d.due.since.IsZero() {
			t.Error("still due after the review was no longer asked")
		}
	})

	t.Run("does not start when a briefing was written since the collection", func(t *testing.T) {
		d, snapshot := autoDashboard(t, 0)
		briefed(t, d)
		asksReview(t, d, snapshot)
		d.collected(ctx)
		// Someone's own agent writes one, with the facts as they now are.
		put(t, d.store, "briefing.json", storedBriefing{WrittenAt: "2026-03-02T10:05:00Z", Viewer: "dana-o"})
		if err := saveBriefed(d.store, briefedFile, "2026-03-02T10:05:00Z", "dana-o", briefingFacts(d.store, snapshot)); err != nil {
			t.Fatal(err)
		}
		d.see(ctx)
		if started(d) != 0 || !d.due.since.IsZero() {
			t.Errorf("%d started and due since %v, want none and not due", started(d), d.due.since)
		}
	})
}
