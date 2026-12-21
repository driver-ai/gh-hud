package main

import (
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
