package main

import (
	"testing"
	"time"
)

func TestAutoHold(t *testing.T) {
	now := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	ago := func(span time.Duration) time.Time { return now.Add(-span) }
	day := func(count int) []time.Time {
		var times []time.Time
		for i := count; i > 0; i-- {
			times = append(times, ago(time.Duration(i)*time.Hour))
		}
		return times
	}
	cases := []struct {
		name    string
		due     int
		confirm int
		seen    time.Time
		started []time.Time
		held    bool
	}{
		{"due twice, in view, none before", 2, 2, ago(5 * time.Second), nil, false},
		{"due once, waiting for the next collection", 1, 2, ago(5 * time.Second), nil, true},
		{"due once with no timer to wait for", 1, 1, ago(5 * time.Second), nil, false},
		{"not due", 0, 2, ago(5 * time.Second), nil, true},
		{"nobody looking", 5, 2, ago(10 * time.Minute), nil, true},
		{"never looked at", 5, 2, time.Time{}, nil, true},
		{"one ten minutes ago", 2, 2, ago(5 * time.Second), []time.Time{ago(10 * time.Minute)}, true},
		{"one an hour ago", 2, 2, ago(5 * time.Second), []time.Time{ago(time.Hour)}, false},
		{"twelve today", 2, 2, ago(5 * time.Second), day(autoDaily), true},
		{"twelve, most of them yesterday", 2, 2, ago(5 * time.Second), append([]time.Time{ago(30 * time.Hour), ago(26 * time.Hour)}, day(autoDaily-2)...), false},
	}
	for _, c := range cases {
		if hold := autoHold(now, c.due, c.confirm, c.seen, c.started); (hold != "") != c.held {
			t.Errorf("%s: held by %q, want held %v", c.name, hold, c.held)
		}
	}
}
