package main

import (
	"strings"
	"testing"
	"time"
)

func TestDrift(t *testing.T) {
	failing := func(names ...string) *Checks {
		checks := &Checks{}
		for _, name := range names {
			checks.Failed = append(checks.Failed, FailedCheck{Name: name})
		}
		return checks
	}
	decision := func(value string) *string { return &value }
	base := func() *Snapshot {
		return &Snapshot{
			Repo: "acme/billing", GeneratedAt: "2026-03-02T10:00:00Z", Viewer: Viewer{Login: "dana-o"},
			Branches: Branches{Default: "main"},
			OpenPRs: []PR{
				{Number: 1, Title: "Round invoice totals", Author: "dana-o", Base: "main", Head: "rounding", CreatedAt: "2026-03-01T10:00:00Z", UpdatedAt: "2026-03-01T10:00:00Z"},
				{Number: 2, Title: "Retry failed exports", Author: "priya-n", Base: "main", Head: "retry", CreatedAt: "2026-03-01T10:00:00Z", UpdatedAt: "2026-03-01T10:00:00Z"},
			},
			Notifications: []Notification{{ID: "7", Reason: "mention", UpdatedAt: "2026-03-01T09:00:00Z", Title: "Export times out"}},
		}
	}
	factsOf := func(snapshot *Snapshot) facts { return repoFacts(snapshot, buildDigest(snapshot, []byte("{}"))) }

	cases := []struct {
		name   string
		change func(*Snapshot)
		due    bool
	}{
		{"nothing", func(*Snapshot) {}, false},
		{"only time passing and checks still running", func(s *Snapshot) {
			s.GeneratedAt = "2026-03-09T10:00:00Z"
			s.OpenPRs[0].Checks = &Checks{Pending: 3}
		}, false},
		{"a review asked of the viewer", func(s *Snapshot) { s.OpenPRs[1].Requested = []string{"dana-o"} }, true},
		{"the viewer's checks failing", func(s *Snapshot) { s.OpenPRs[0].Checks = failing("test") }, true},
		{"changes requested of the viewer", func(s *Snapshot) { s.OpenPRs[0].ReviewDecision = decision("CHANGES_REQUESTED") }, true},
		{"a conflict on the viewer's", func(s *Snapshot) { s.OpenPRs[0].Mergeable = "CONFLICTING" }, true},
		{"a new notification", func(s *Snapshot) {
			s.Notifications = append(s.Notifications, Notification{ID: "8", Reason: "review_requested", UpdatedAt: "2026-03-02T09:00:00Z"})
		}, true},
		{"new activity on a notification", func(s *Snapshot) { s.Notifications[0].UpdatedAt = "2026-03-02T09:30:00Z" }, true},
		{"a notification only subscribed to", func(s *Snapshot) {
			s.Notifications = append(s.Notifications, Notification{ID: "9", Reason: "subscribed", UpdatedAt: "2026-03-02T09:00:00Z"})
		}, false},
		{"someone else's failing", func(s *Snapshot) { s.OpenPRs[1].Checks = failing("test") }, false},
		{"the viewer's approved", func(s *Snapshot) { s.OpenPRs[0].ReviewDecision = decision("APPROVED") }, false},
		{"a few opened and merged by others", func(s *Snapshot) {
			for number := 10; number < 14; number++ {
				s.OpenPRs = append(s.OpenPRs, PR{Number: number, Title: "Tidy the importer", Author: "sam-k", Base: "main", Head: "tidy-" + itoa(number)})
				s.MergedPRs = append(s.MergedPRs, PR{Number: number + 10, Title: "Tidy the exporter", Author: "sam-k", Base: "main", MergedAt: "2026-03-02T08:00:00Z"})
			}
		}, false},
		{"many opened by others", func(s *Snapshot) {
			for number := 10; number < 20; number++ {
				s.OpenPRs = append(s.OpenPRs, PR{Number: number, Title: "Tidy the importer", Author: "sam-k", Base: "main", Head: "tidy-" + itoa(number)})
			}
		}, true},
		{"dependency updates, however many", func(s *Snapshot) {
			for number := 10; number < 40; number++ {
				s.OpenPRs = append(s.OpenPRs, PR{Number: number, Title: "Bump a library", Author: "dependabot[bot]", Base: "main", Head: "bump-" + itoa(number)})
			}
		}, false},
	}
	then := factsOf(base())
	for _, c := range cases {
		snapshot := base()
		c.change(snapshot)
		score, _ := drift(then, factsOf(snapshot))
		if due := score >= driftThreshold; due != c.due {
			t.Errorf("%s: weighs %d, so due is %v, want %v", c.name, score, due, c.due)
		}
	}

	t.Run("a failing check that goes on failing is not news again", func(t *testing.T) {
		red := base()
		red.OpenPRs[0].Checks = failing("lint", "test")
		still := base()
		still.OpenPRs[0].Checks = failing("test")
		if score, _ := drift(factsOf(red), factsOf(still)); score >= driftThreshold {
			t.Errorf("one of two failing checks passing weighs %d, want less than %d", score, driftThreshold)
		}
		other := base()
		other.OpenPRs[0].Checks = failing("build")
		if score, _ := drift(factsOf(red), factsOf(other)); score < driftThreshold {
			t.Errorf("another check failing weighs %d, want at least %d", score, driftThreshold)
		}
	})

	t.Run("a merged pull request of the viewer's does not count its parts too", func(t *testing.T) {
		red := base()
		red.OpenPRs[0].Checks = failing("test")
		red.OpenPRs[0].Mergeable = "CONFLICTING"
		merged := base()
		merged.OpenPRs = merged.OpenPRs[1:]
		score, why := drift(factsOf(red), factsOf(merged))
		if score != 3 || len(why) != 1 || why[0] != "mine pr:1" {
			t.Errorf("weighs %d for %v, want 3 for the pull request alone", score, why)
		}
	})
}

func TestAllDrift(t *testing.T) {
	at := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	base := func() *AllSnapshot {
		snapshot := &AllSnapshot{GeneratedAt: "2026-03-02T10:00:00Z", Viewer: Viewer{Login: "dana-o"}}
		own := AllPR{Repo: "acme/billing"}
		own.PR = PR{Number: 1, Title: "Round invoice totals", Author: "dana-o", Base: "main", Head: "rounding", UpdatedAt: "2026-03-01T10:00:00Z"}
		snapshot.PRs = []AllPR{own}
		return snapshot
	}
	factsOf := func(snapshot *AllSnapshot) facts { return allFacts(snapshot, buildAllDigest(snapshot, nil, at)) }
	asked := func(how string) *AllSnapshot {
		snapshot := base()
		other := AllPR{Repo: "acme/web", Asked: how}
		other.PR = PR{Number: 5, Title: "Show totals in the header", Author: "priya-n", Base: "main", Head: "totals", UpdatedAt: "2026-03-02T09:00:00Z"}
		snapshot.PRs = append(snapshot.PRs, other)
		return snapshot
	}
	then := factsOf(base())
	if score, _ := drift(then, factsOf(base())); score != 0 {
		t.Errorf("the same snapshot weighs %d, want 0", score)
	}
	if score, _ := drift(then, factsOf(asked("you"))); score < driftThreshold {
		t.Errorf("a review asked by name weighs %d, want at least %d", score, driftThreshold)
	}
	if score, _ := drift(then, factsOf(asked("team"))); score == 0 || score >= driftThreshold {
		t.Errorf("a review asked of a team weighs %d, want some but less than %d", score, driftThreshold)
	}
}

func TestSay(t *testing.T) {
	t.Run("the heaviest are worded and the rest counted", func(t *testing.T) {
		then := facts{"mine pr:1": "", "mine pr:4": "", "review pr:7": ""}
		now := facts{
			"mine pr:4": "", "mine.review pr:4": "APPROVED", "merged pr:1": "",
			"review pr:9": "", "notif notif:a": "2026-03-02T10:00:00Z", "notif notif:b": "2026-03-02T10:05:00Z",
			"open pr:12": "ab12", "merged pr:13": "",
		}
		said, count, more := say(changesSince(then, now))
		want := []string{"2 notifications about you", "your review asked on #9", "#4 approved"}
		if strings.Join(said, "; ") != strings.Join(want, "; ") {
			t.Errorf("said %q, want %q", said, want)
		}
		// Left unsaid: #1 merged, the review no longer asked on #7, one opened, one merged.
		if count != 8 || more != 4 {
			t.Errorf("counts %d with %d unsaid, want 8 with 4", count, more)
		}
	})

	t.Run("a pull request of the viewer's that merged is said once", func(t *testing.T) {
		said, count, more := say(changesSince(facts{"mine pr:1": ""}, facts{"merged pr:1": ""}))
		if len(said) != 1 || said[0] != "#1 merged" || count != 1 || more != 0 {
			t.Errorf("said %q, counting %d with %d unsaid, want only that #1 merged", said, count, more)
		}
	})

	t.Run("a release that is gone is not named", func(t *testing.T) {
		said, _, _ := say(changesSince(facts{"release": "v1.4.0"}, facts{}))
		if len(said) != 1 || said[0] != "the latest release is gone" {
			t.Errorf("said %q, want that the latest release is gone", said)
		}
		said, _, _ = say(changesSince(facts{"release": "v1.4.0"}, facts{"release": "v1.5.0"}))
		if len(said) != 1 || said[0] != "release v1.5.0" {
			t.Errorf("said %q, want the new release named", said)
		}
	})

	t.Run("across repositories a pull request is named in full", func(t *testing.T) {
		said, _, _ := say(changesSince(facts{"mine acme/billing|pr:1": ""}, facts{"mine.conflicts acme/billing|pr:1": "", "mine acme/billing|pr:1": ""}))
		if len(said) != 1 || said[0] != "acme/billing#1 has conflicts" {
			t.Errorf("said %q, want the conflict on acme/billing#1", said)
		}
	})
}
