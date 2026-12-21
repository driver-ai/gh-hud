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
		held    bool
	}{
		{"due at two collections five minutes apart, in view, none before", settled, settle, inView, nil, false},
		{"due once, waiting for the next collection", dueFor{since: ago(time.Minute), latest: ago(time.Minute)}, settle, inView, nil, true},
		{"due again seconds later, as after Refresh", dueFor{since: ago(time.Minute), latest: ago(40 * time.Second)}, settle, inView, nil, true},
		{"due once with no timer to wait for", dueFor{since: ago(time.Minute), latest: ago(time.Minute)}, 0, inView, nil, false},
		{"not due", dueFor{}, settle, inView, nil, true},
		{"not due with no timer", dueFor{}, 0, inView, nil, true},
		{"nobody looking", settled, settle, ago(10 * time.Minute), nil, true},
		{"never looked at", settled, settle, time.Time{}, nil, true},
		{"one ten minutes ago", settled, settle, inView, []time.Time{ago(10 * time.Minute)}, true},
		{"one an hour ago", settled, settle, inView, []time.Time{ago(time.Hour)}, false},
		{"twelve today", settled, settle, inView, day(autoDaily), true},
		{"twelve, most of them yesterday", settled, settle, inView, append([]time.Time{ago(30 * time.Hour), ago(26 * time.Hour)}, day(autoDaily-2)...), false},
	}
	for _, c := range cases {
		if held := autoHeld(now, c.due, c.settle, c.seen, c.started); held != c.held {
			t.Errorf("%s: held is %v, want %v", c.name, held, c.held)
		}
	}
}
