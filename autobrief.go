package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"
)

// With --auto-briefing a dashboard asks the agent for a briefing itself,
// which otherwise only a click does. It is held to four conditions, so that
// it spends the viewer's Claude usage only on a briefing someone will read:
//
//   - what the briefing was written from has moved past driftThreshold
//     (see drift.go);
//   - the next collection found the same, so a check that fails and passes
//     again on a second try starts nothing;
//   - a page showing the dashboard is in view. Changes that add up while
//     nobody looks cost one briefing when someone does, not one each time;
//   - the last automatic one, finished or failed, started more than
//     autoCooldown ago, and fewer than autoDaily started in the last day.

// autoBriefing is what a dashboard needs to start a briefing by itself.
type autoBriefing struct {
	agent, model string
	// confirm is how many collections in a row must find a briefing due: two,
	// or one when the dashboard does not collect on a timer.
	confirm int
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

// autoHold says what keeps an automatic briefing from starting now, or ""
// when nothing does. due is how many collections in a row found one due,
// seen when a page last had the dashboard in view, and started when the
// automatic briefings so far began.
func autoHold(now time.Time, due, confirm int, seen time.Time, started []time.Time) string {
	started = withinDay(started, now)
	switch {
	case due < confirm:
		return "not enough has changed"
	case now.Sub(seen) >= presentWindow:
		return "no page has it in view"
	case len(started) > 0 && now.Sub(started[len(started)-1]) < autoCooldown:
		return "the last one is too recent"
	case len(started) >= autoDaily:
		return "enough for one day"
	}
	return ""
}

// movedBy is how far the dashboard's snapshot has moved from what its
// briefing was written from, and the heaviest changes. With no briefing for
// the account signed in, that is the whole threshold. A briefing with no
// facts saved beside it, as one written by an older gh hud, is taken to be
// current: the snapshot's facts become its own.
func (d *dashboard) movedBy(ctx context.Context) (int, []string) {
	var now facts
	var viewer, writtenAt string
	store, name := d.store, briefedFile
	if d.all {
		snapshot, _ := viewersAll(ctx)
		if snapshot == nil || snapshot.PRsAsOf == "" || snapshot.NotificationsAsOf == "" {
			return 0, nil
		}
		now, viewer = allFacts(snapshot, buildAllDigest(snapshot, folderMarks(), time.Now())), snapshot.Viewer.Login
		if briefing, _ := viewersAllBriefing(ctx); briefing != nil {
			writtenAt = briefing.WrittenAt
		}
		store, name = &Store{dir: rootDir()}, allBriefedFile
	} else {
		snapshot, _ := d.store.viewersSnapshot(ctx)
		if snapshot == nil {
			return 0, nil
		}
		now, viewer = repoFacts(snapshot, buildDigest(snapshot, d.store.read("state.json", "{}"))), snapshot.Viewer.Login
		_, writtenAt = d.store.viewersBriefing(ctx)
	}
	if writtenAt == "" {
		return driftThreshold, []string{"no briefing yet"}
	}
	saved := readBriefed(store, name)
	if saved == nil || saved.Briefing != writtenAt || saved.Viewer != viewer {
		if err := saveBriefed(store, name, writtenAt, viewer, now); err != nil {
			fmt.Fprintln(os.Stderr, d.name()+": cannot save what the briefing was written from:", err)
		}
		return 0, nil
	}
	return drift(saved.Facts, now)
}

// collected is called after each collection that worked: it counts the
// collections in a row that found a briefing due.
func (d *dashboard) collected(ctx context.Context) {
	if d.auto == nil {
		return
	}
	score, _ := d.movedBy(ctx)
	d.mu.Lock()
	if score >= driftThreshold {
		d.due++
	} else {
		d.due = 0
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
	if d.auto == nil || !d.deciding.TryLock() {
		return
	}
	defer d.deciding.Unlock()
	now := time.Now()
	d.mu.Lock()
	held := d.briefing || autoHold(now, d.due, d.auto.confirm, d.seen, d.started) != ""
	d.mu.Unlock()
	if held {
		return
	}
	score, why := d.movedBy(ctx)
	d.mu.Lock()
	if score < driftThreshold {
		d.due = 0
		d.mu.Unlock()
		return
	}
	d.started = append(withinDay(d.started, now), now)
	d.mu.Unlock()
	fmt.Fprintf(os.Stderr, "%s: writing a briefing, for what changed since the last (%s)\n", d.name(), strings.Join(why, ", "))
	d.writeBriefing(ctx, d.auto.agent, d.auto.model)
}
