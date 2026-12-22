package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// With --auto-briefing a dashboard asks the agent for a briefing itself,
// which otherwise only a click does. It is held to four conditions, so that
// it spends the viewer's Claude usage only on a briefing someone will read:
//
//   - what the briefing was written from has moved past driftThreshold
//     (see drift.go);
//   - a collection some time later found the same, so a check that fails
//     and passes again on a second try starts nothing;
//   - a page showing the dashboard is in view. Changes that add up while
//     nobody looks cost one briefing when someone does, not one each time;
//   - the last automatic one, finished or failed, started more than
//     autoCooldown ago, and fewer than autoDaily started in the last day.
//     Both count every dashboard of this gh hud together, the view of all
//     repositories included: the usage they spend is one person's. After
//     one fails the wait doubles, and again for each failure after it,
//     until a briefing is written: what made it fail, such as claude being
//     signed out, is usually still so half an hour later.

// autoBriefing is what a dashboard needs to start a briefing by itself.
// Every dashboard of the process has the same one.
type autoBriefing struct {
	agent, model string
	// settle is how long a briefing must have stayed due, from the first
	// collection that found it so to the latest: half the time between
	// collections, which the next one on the timer is past and one started
	// right after by Refresh, a reload or a closed pull request is not. It
	// is 0 when the dashboard does not collect on a timer.
	settle time.Duration

	// deciding is held while a dashboard decides whether to start one, so
	// the limits it read still stand when it does. A dashboard that finds
	// it held looks again at its next collection or status.
	deciding sync.Mutex

	mu sync.Mutex
	// started is when the automatic briefings of the last day began, on any
	// dashboard.
	started []time.Time
	// failed is how many automatic briefings in a row have failed.
	failed int
}

// cooldownAfter is how long after an automatic briefing starts the next may:
// autoCooldown, doubled for each failure in a row, up to a day.
func cooldownAfter(failed int) time.Duration {
	wait := autoCooldown
	for ; failed > 0 && wait < 24*time.Hour; failed-- {
		wait *= 2
	}
	return min(wait, 24*time.Hour)
}

// ended notes how an automatic briefing ended.
func (a *autoBriefing) ended(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.failed++
	} else {
		a.failed = 0
	}
}

// clicked is what a briefing started by a click reports to: one that works
// shows that briefings can be written again. With no automatic briefings
// (a nil a) it is nil.
func (a *autoBriefing) clicked() func(error) {
	if a == nil {
		return nil
	}
	return func(err error) {
		if err == nil {
			a.ended(nil)
		}
	}
}

// begun is when the automatic briefings of the day before now began, and
// how long the next must wait after the last.
func (a *autoBriefing) begun(now time.Time) ([]time.Time, time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.started = withinDay(a.started, now)
	return a.started, cooldownAfter(a.failed)
}

// begin notes that one starts now.
func (a *autoBriefing) begin(now time.Time) {
	a.mu.Lock()
	a.started = append(withinDay(a.started, now), now)
	a.mu.Unlock()
}

const (
	// presentWindow is how long a dashboard counts as in view after its page
	// last said so. A page in view says so every 20 seconds.
	presentWindow = 45 * time.Second
	autoCooldown  = 30 * time.Minute
	autoDaily     = 12
)

// withinDay keeps the times in the day before now.
func withinDay(times []time.Time, now time.Time) []time.Time {
	var kept []time.Time
	for _, at := range times {
		if now.Sub(at) < 24*time.Hour {
			kept = append(kept, at)
		}
	}
	return kept
}

// dueFor is the run of collections that found a briefing due: when the
// first of them ended and when the latest did. Both are zero when the last
// collection found none due.
type dueFor struct{ since, latest time.Time }

// autoHeld says something keeps an automatic briefing from starting now:
// it has not stayed due for settle, no page has had the dashboard in view
// since seen, the last of started is less than cooldown ago, or there were
// enough today.
func autoHeld(now time.Time, due dueFor, settle time.Duration, seen time.Time, started []time.Time, cooldown time.Duration) bool {
	started = withinDay(started, now)
	switch {
	case due.since.IsZero() || due.latest.Sub(due.since) < settle:
	case now.Sub(seen) >= presentWindow:
	case len(started) > 0 && now.Sub(started[len(started)-1]) < cooldown:
	case len(started) >= autoDaily:
	default:
		return false
	}
	return true
}

// movedBy is how far the dashboard's snapshot has moved from what its
// briefing was written from, and the heaviest changes. With no briefing for
// the account signed in, that is the whole threshold.
func (d *dashboard) movedBy(ctx context.Context) (int, []string) {
	then, now, briefing := d.sinceBriefing(ctx, true)
	switch {
	case now == nil:
		return 0, nil
	case !briefing:
		return driftThreshold, []string{"no briefing yet"}
	}
	return drift(then, now)
}

// driftView is what a page is told of how its briefing has aged.
type driftView struct {
	// Count is how many things changed since the briefing was written, Changes
	// says the heaviest of them in words, and More is how many those leave out.
	Count   int      `json:"count"`
	Changes []string `json:"changes"`
	More    int      `json:"more"`
	// Due says enough changed for a new briefing, and Far that so much did
	// that the briefing's headline should no longer lead the page.
	Due bool `json:"due"`
	Far bool `json:"far"`
}

// farDrift is how much must have changed for a briefing's headline to give
// way to the computed one: twice what makes a new briefing due.
const farDrift = 2 * driftThreshold

// agedKept is how long what aged found is kept while the files it read are
// unchanged. Done and Snooze change what counts without touching them, and
// show up when it is asked again.
const agedKept = time.Minute

// aged is what changed since the dashboard's briefing, written at writtenAt,
// or nil when nothing did or there is no briefing to compare with. A page's
// poll asks, as often as every 400 ms while a collection lands, so what it
// finds is kept until the snapshot, the saved facts or the briefing change:
// working it out reads and digests the whole snapshot. It also only reads.
// A briefing with no facts beside it is given them after the next
// collection, not here, where a poll that lands between the agent saving a
// briefing and saving its facts would put the snapshot's in their place.
func (d *dashboard) aged(ctx context.Context, writtenAt string) *driftView {
	// The view of all repositories has no store of its own.
	var snapshot, saved string
	if d.all {
		root := &Store{dir: rootDir()}
		snapshot, saved = root.path(allFile), root.path(allBriefedFile)
	} else {
		snapshot, saved = d.store.path("data.json"), d.store.path(briefedFile)
	}
	key := writtenAt + "|" + stamp(snapshot) + "|" + stamp(saved)
	d.mu.Lock()
	if key == d.agedFor && time.Since(d.agedAt) < agedKept {
		view := d.agedView
		d.mu.Unlock()
		return view
	}
	d.mu.Unlock()
	view := d.age(ctx)
	d.mu.Lock()
	d.agedFor, d.agedAt, d.agedView = key, time.Now(), view
	d.mu.Unlock()
	return view
}

// stamp tells one writing of a file from the next: its size and time.
func stamp(path string) string {
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprint(info.Size(), info.ModTime().UnixNano())
}

// age is aged, worked out anew.
func (d *dashboard) age(ctx context.Context) *driftView {
	then, now, briefing := d.sinceBriefing(ctx, false)
	if now == nil || !briefing {
		return nil
	}
	changes := changesSince(then, now)
	if len(changes) == 0 {
		return nil
	}
	score := 0
	for _, change := range changes {
		score += change.weight
	}
	view := &driftView{Due: score >= driftThreshold, Far: score >= farDrift}
	view.Changes, view.Count, view.More = say(changes)
	return view
}

// sinceBriefing is the facts the dashboard's briefing was written from and
// the facts of its snapshot now. now is nil when there is no whole snapshot,
// and briefing false when the account signed in has no briefing. A briefing
// with no facts saved beside it, as one written by an older gh hud, is taken
// to be current, and with seed the snapshot's facts become its own.
func (d *dashboard) sinceBriefing(ctx context.Context, seed bool) (then, now facts, briefing bool) {
	var viewer, writtenAt string
	store, name := d.store, briefedFile
	if d.all {
		snapshot, _ := viewersAll(ctx)
		if snapshot == nil || snapshot.PRsAsOf == "" || snapshot.NotificationsAsOf == "" {
			return nil, nil, false
		}
		now, viewer = allBriefingFacts(snapshot), snapshot.Viewer.Login
		if written, _ := viewersAllBriefing(ctx); written != nil {
			writtenAt = written.WrittenAt
		}
		store, name = &Store{dir: rootDir()}, allBriefedFile
	} else {
		snapshot, _ := d.store.viewersSnapshot(ctx)
		if snapshot == nil {
			return nil, nil, false
		}
		now, viewer = briefingFacts(d.store, snapshot), snapshot.Viewer.Login
		_, writtenAt = d.store.viewersBriefing(ctx)
	}
	// A briefing written since the last look, by whoever, shows they can be
	// written again: the wait that failures lengthened starts over.
	d.mu.Lock()
	newer := d.wrote != "" && writtenAt != "" && writtenAt != d.wrote
	if writtenAt != "" {
		d.wrote = writtenAt
	}
	d.mu.Unlock()
	if newer && d.auto != nil {
		d.auto.ended(nil)
	}
	if writtenAt == "" {
		return nil, now, false
	}
	saved := readBriefed(store, name)
	if saved == nil || saved.Briefing != writtenAt || saved.Viewer != viewer {
		if !seed {
			return now, now, true
		}
		if err := saveBriefed(store, name, writtenAt, viewer, now); err != nil {
			fmt.Fprintln(os.Stderr, d.name()+": cannot save what the briefing was written from:", err)
		}
		return now, now, true
	}
	return saved.Facts, now, true
}

// collected is called after each collection that worked: it notes how long
// collections have found a briefing due. A briefing with no facts beside it
// is given the snapshot's here whether or not the dashboard starts briefings
// itself, since the page tells what changed since either way.
func (d *dashboard) collected(ctx context.Context) {
	score, _ := d.movedBy(ctx)
	if d.auto == nil {
		return
	}
	d.mu.Lock()
	switch now := time.Now(); {
	case score < driftThreshold:
		d.due = dueFor{}
	case d.due.since.IsZero():
		d.due = dueFor{since: now, latest: now}
	default:
		d.due.latest = now
	}
	d.mu.Unlock()
	d.maybeBrief(ctx)
}

// see notes that a page has the dashboard in view, which may be what a
// briefing was waiting for.
func (d *dashboard) see(ctx context.Context) {
	d.mu.Lock()
	d.seen = time.Now()
	d.mu.Unlock()
	d.maybeBrief(ctx)
}

// maybeBrief starts a briefing when nothing holds it. The snapshot is read
// again only then, since a briefing written since the last collection, by a
// click or by an agent asked to, leaves nothing due.
func (d *dashboard) maybeBrief(ctx context.Context) {
	if d.auto == nil || !d.auto.deciding.TryLock() {
		return
	}
	defer d.auto.deciding.Unlock()
	now := time.Now()
	started, cooldown := d.auto.begun(now)
	d.mu.Lock()
	held := d.briefing || autoHeld(now, d.due, d.auto.settle, d.seen, started, cooldown)
	d.mu.Unlock()
	if held {
		return
	}
	score, why := d.movedBy(ctx)
	d.mu.Lock()
	if score < driftThreshold {
		d.due = dueFor{}
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	// A click may have started one since the look above. That one is not
	// automatic, and does not count against the limits.
	if d.writeBriefing(ctx, d.auto.agent, d.auto.model, true, d.auto.ended) {
		d.auto.begin(now)
		fmt.Fprintf(os.Stderr, "%s: writing a briefing, for what changed since the last (%s)\n", d.name(), strings.Join(why, ", "))
	}
}
