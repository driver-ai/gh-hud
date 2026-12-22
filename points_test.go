package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestBriefingPointDecoding(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []briefingPoint
	}{
		{"strings", `["Retry limit on webhook delivery #123"]`, []briefingPoint{{Text: "Retry limit on webhook delivery #123"}}},
		{"objects", `[{"action":"review","text":"Retry limit #123","repo":"acme/billing"}]`, []briefingPoint{{Action: "review", Text: "Retry limit #123", Repo: "acme/billing"}}},
		{"mixed", `["Old line", {"action":"fix","text":"Flaky test"}]`, []briefingPoint{{Text: "Old line"}, {Action: "fix", Text: "Flaky test"}}},
		{"no text", `[{"action":"merge"}]`, []briefingPoint{{Action: "merge"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var got []briefingPoint
			if err := json.Unmarshal([]byte(test.in), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("got %+v, want %+v", got, test.want)
			}
		})
	}
	var bad []briefingPoint
	if err := json.Unmarshal([]byte(`[3]`), &bad); err == nil {
		t.Fatal("a number is not a point")
	}
}

func TestCheckPoints(t *testing.T) {
	many := []briefingPoint{{Text: "a"}, {Text: "b"}, {Text: "c"}, {Text: "d"}, {Text: "e"}}
	tests := []struct {
		name   string
		points []briefingPoint
		want   string // a substring of the problem, or "" for none
	}{
		{"none", nil, ""},
		{"no action", []briefingPoint{{Text: "Retry limit #123"}}, ""},
		{"unknown action", []briefingPoint{{Action: "ship", Text: "x"}}, "reply, review, fix, merge, close, look"},
		{"no text", []briefingPoint{{Action: "fix"}}, "points[0].text is required"},
		{"fifth point", many, "5 points; the limit is 4"},
		{"too long", []briefingPoint{{Text: strings.Repeat("x", maxPoint+1)}}, "the limit is 120"},
	}
	for _, action := range pointActions {
		tests = append(tests, struct {
			name   string
			points []briefingPoint
			want   string
		}{"action " + action, []briefingPoint{{Action: action, Text: "x"}}, ""})
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := strings.Join(checkPoints(test.points), "; ")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Fatalf("problems %q, want %q", got, test.want)
			}
		})
	}
}

func TestBriefingWithoutHeadline(t *testing.T) {
	in := briefingInput{Points: []briefingPoint{{Action: "review", Text: "Retry limit #123"}}}
	if problems := checkBriefing(in, &Snapshot{}); len(problems) > 0 {
		t.Fatalf("a briefing needs no headline: %v", problems)
	}
	all := allBriefingInput{Points: []briefingPoint{{Action: "reply", Text: "Question on #123", Repo: "acme/billing"}}}
	problems := checkAllBriefing(all, &AllSnapshot{})
	if len(problems) != 1 || !strings.Contains(problems[0], "acme/billing") {
		t.Fatalf("want one problem naming the repository, got %v", problems)
	}
}

func TestStoredBriefingRoundTrip(t *testing.T) {
	old := `{"headline":"Two things need you","points":["Retry limit #123","Flaky test"],"items":{}}`
	var stored storedBriefing
	if err := json.Unmarshal([]byte(old), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Headline == "" || len(stored.Points) != 2 || stored.Points[1].Text != "Flaky test" {
		t.Fatalf("old briefing did not load: %+v", stored)
	}
	stored.Points = []briefingPoint{{Action: "merge", Text: "Retry limit #123"}, {Text: "Old line"}}
	raw, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	var again storedBriefing
	if err := json.Unmarshal(raw, &again); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again.Points, stored.Points) {
		t.Fatalf("got %+v, want %+v", again.Points, stored.Points)
	}
}

func TestCheckPointRefs(t *testing.T) {
	known := map[string]bool{"pr:123": true, "notif:456": true}
	tests := []struct {
		name string
		ref  string
		want string // a substring of the problem, or "" for none
	}{
		{"none", "", ""},
		{"a pull request in the digest", "pr:123", ""},
		{"a notification in the digest", "notif:456", ""},
		{"not in the digest", "pr:999", `points[0].ref "pr:999" is not an open item in the digest`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := strings.Join(checkPointRefs([]briefingPoint{{Text: "x", Ref: test.ref}}, known, "pr:123"), "; ")
			if test.want == "" && got != "" || !strings.Contains(got, test.want) {
				t.Fatalf("problems %q, want %q", got, test.want)
			}
		})
	}
}
