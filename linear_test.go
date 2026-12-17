package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// standIn serves as Linear for one test, answering each request with what
// `answer` returns and keeping what was asked.
func standIn(t *testing.T, answer func(call int, vars map[string]any) (int, string)) *[]map[string]any {
	t.Helper()
	asked := []map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "lin_api_test" {
			t.Errorf("Authorization = %q, want the key as it is", got)
		}
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Variables map[string]any `json:"variables"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("unreadable request: %v", err)
		}
		asked = append(asked, body.Variables)
		status, text := answer(len(asked), body.Variables)
		w.WriteHeader(status)
		io.WriteString(w, text)
	}))
	real := linearURL
	linearURL = server.URL
	t.Cleanup(func() { linearURL = real; server.Close() })
	return &asked
}

func pr(number int, updated, merged string, keys ...string) PR {
	return PR{Number: number, UpdatedAt: updated, MergedAt: merged, Linear: keys}
}

func TestWantFromLinear(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	open := []PR{pr(10, "2026-12-10T10:00:00Z", "", "ENG-120"), pr(11, "2026-12-09T10:00:00Z", "", "ENG-121", "SHA-256")}
	merged := []PR{
		pr(8, "2026-12-05T10:00:00Z", "2026-12-05T10:00:00Z", "ENG-118", "WEB-40"),
		pr(3, "2026-11-01T10:00:00Z", "2026-11-01T10:00:00Z", "ENG-100", "WEB-12"),
	}

	want := wantFromLinear(LinearSettings{}, open, merged, now)
	// SHA is on one pull request, which is not enough to be a team.
	if !reflect.DeepEqual(want.teams, []string{"ENG", "WEB"}) {
		t.Errorf("teams = %v", want.teams)
	}
	// ENG-100 and WEB-12 merged too long ago to still be asked for by name.
	if !reflect.DeepEqual(want.linked, map[string][]int{"ENG": {118, 120, 121}, "WEB": {40}}) {
		t.Errorf("linked = %v", want.linked)
	}

	named := wantFromLinear(LinearSettings{Teams: []string{" web ", "WEB"}}, open, merged, now)
	if !reflect.DeepEqual(named.teams, []string{"WEB"}) || !reflect.DeepEqual(named.linked, map[string][]int{"WEB": {40}}) {
		t.Errorf("with teams named: teams = %v, linked = %v", named.teams, named.linked)
	}

	none := wantFromLinear(LinearSettings{}, []PR{pr(1, "", "")}, nil, now)
	if none.teams == nil || len(none.teams) != 0 {
		t.Errorf("no keys: teams = %#v, want an empty list", none.teams)
	}
}

const linearPage1 = `{"data": {"viewer": {"id": "u-me"}, "issues": {"pageInfo": {"hasNextPage": true, "endCursor": "c1"}, "nodes": [
  {"identifier": "ENG-120", "title": "Export fails on large files", "url": "https://linear.app/acme/issue/ENG-120/x", "priority": 2,
   "createdAt": "2026-12-01T09:00:00.000Z", "updatedAt": "2026-12-10T09:00:00.000Z", "startedAt": "2026-12-02T09:00:00.000Z",
   "state": {"name": "In Review", "type": "started"},
   "assignee": {"id": "u-me", "name": "Somebody Else Entirely", "displayName": "me", "email": "me@acme.example"},
   "attachments": {"nodes": [{"url": "https://github.com/Acme/App/pull/10"}, {"url": "https://github.com/acme/other/pull/7"}, {"url": "https://github.com/acme/app/pull/10#issuecomment-1"}]}},
  {"identifier": "ENG-121", "title": "Rate limit the importer", "url": "https://linear.app/acme/issue/ENG-121/x", "priority": 0,
   "createdAt": "2026-12-01T09:00:00.000Z", "updatedAt": "2026-12-09T09:00:00.000Z",
   "state": {"name": "Todo", "type": "unstarted"},
   "assignee": {"id": "u-2", "name": "Dana Okafor", "displayName": "dana", "email": "dana@acme.example", "gitHubUserId": "4242"},
   "attachments": {"nodes": []}}
]}}}`

const linearPage2 = `{"data": {"viewer": {"id": "u-me"}, "issues": {"pageInfo": {"hasNextPage": false, "endCursor": "c2"}, "nodes": [
  {"identifier": "ENG-121", "title": "Listed twice", "url": "", "priority": 0, "createdAt": "", "updatedAt": "", "state": {"name": "Todo", "type": "unstarted"}, "attachments": {"nodes": []}},
  {"identifier": "ENG-118", "title": "Remove the old exporter", "url": "https://linear.app/acme/issue/ENG-118/x", "priority": 4,
   "createdAt": "2026-11-20T09:00:00.000Z", "updatedAt": "2026-12-05T10:05:00.000Z", "completedAt": "2026-12-05T10:05:00.000Z",
   "state": {"name": "Shipped", "type": "completed"},
   "assignee": {"id": "u-3", "name": "Lee Park", "displayName": "lee", "email": "lee@acme.example"},
   "attachments": {"nodes": [{"url": "https://github.com/acme/app/pull/8"}]}},
  {"identifier": "ENG-119", "title": "Someone with a common name", "url": "", "priority": 0, "createdAt": "", "updatedAt": "",
   "state": {"name": "Doing", "type": "some-later-type"}, "startedAt": "2026-12-03T09:00:00.000Z",
   "assignee": {"id": "u-4", "name": "Sam Lee", "displayName": "sam", "email": "sam@acme.example"},
   "attachments": {"nodes": []}},
  {"identifier": "ENG-117", "title": "Nobody's", "url": "", "priority": 0, "createdAt": "", "updatedAt": "",
   "state": {"name": "Backlog", "type": "backlog"}, "attachments": {"nodes": []}}
]}}}`

func TestLinearIssues(t *testing.T) {
	asked := standIn(t, func(call int, vars map[string]any) (int, string) {
		if call == 1 {
			return 200, linearPage1
		}
		return 200, linearPage2
	})
	want := linearWant{teams: []string{"ENG"}, linked: map[string][]int{"ENG": {118, 120}}}
	viewer := ghUser{Login: "me-on-github", Name: "Me", ID: 1}
	people := map[string]Person{
		"dana-o":   {Name: "Not Her Linear Name", ID: 4242},
		"leepark":  {Name: "lee park"},
		"sam1":     {Name: "Sam Lee"},
		"sam2":     {Name: "Sam Lee"},
		"renovate": {Name: "Lee Park", Bot: true},
	}
	issues, more, err := linearIssues(context.Background(), "lin_api_test", Repo{Owner: "acme", Name: "app"}, want, viewer,
		func() map[string]Person { return people }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if more {
		t.Error("more = true after the last page")
	}

	if len(*asked) != 2 || (*asked)[0]["cursor"] != nil || (*asked)[1]["cursor"] != "c1" {
		t.Errorf("asked for pages %v", *asked)
	}
	// Linear reads conditions side by side inside an `or` as alternatives, so each alternative must be one `and`.
	for _, alternative := range (*asked)[0]["filter"].(map[string]any)["or"].([]any) {
		conditions, _ := alternative.(map[string]any)["and"].([]any)
		if len(alternative.(map[string]any)) != 1 || len(conditions) < 2 {
			t.Errorf("alternative %v is not a single `and`", alternative)
		}
		for _, condition := range conditions {
			if len(condition.(map[string]any)) != 1 {
				t.Errorf("condition %v holds more than one thing", condition)
			}
		}
	}
	filter, _ := json.Marshal((*asked)[0]["filter"])
	for _, part := range []string{`"in":["ENG"]`, `"in":["started","unstarted"]`, `"null":false`, `"eq":"ENG"`, `"in":[118,120]`} {
		if !strings.Contains(string(filter), part) {
			t.Errorf("filter %s lacks %s", filter, part)
		}
	}

	got := map[string]Issue{}
	keys := []string{}
	for _, issue := range issues {
		got[issue.Key] = issue
		keys = append(keys, issue.Key)
	}
	if !reflect.DeepEqual(keys, []string{"ENG-120", "ENG-121", "ENG-118", "ENG-119", "ENG-117"}) {
		t.Fatalf("keys = %v", keys)
	}
	for key, want := range map[string]struct {
		stage, state, assignee string
		prs                    []int
	}{
		// The key's owner is the viewer whatever Linear calls them, and only this repository's pull requests count.
		"ENG-120": {stageStarted, "In Review", "me-on-github", []int{10}},
		// Matched by the GitHub account connected to Linear.
		"ENG-121": {stageTodo, "Todo", "dana-o", []int{}},
		// Matched by name, ignoring case and the bot of the same name.
		"ENG-118": {stageDone, "Shipped", "leepark", []int{8}},
		// Two people share the name, so neither is chosen. The type is new, so the dates decide.
		"ENG-119": {stageStarted, "Doing", "", []int{}},
		"ENG-117": {stageBacklog, "Backlog", "", []int{}},
	} {
		issue := got[key]
		if issue.Stage != want.stage || issue.State != want.state || issue.Assignee != want.assignee || !reflect.DeepEqual(issue.PRs, want.prs) || issue.Source != "linear" {
			t.Errorf("%s = %+v", key, issue)
		}
	}
	if got["ENG-118"].ClosedAt == "" || got["ENG-120"].Priority != 2 || got["ENG-119"].AssigneeName != "Sam Lee" || got["ENG-117"].AssigneeName != "" {
		t.Errorf("details: %+v", got)
	}

	// What context.json says wins over every other match.
	who := matchLinear(viewer, "u-me", people, map[string]string{"SAM@acme.example": "@sam2", "Dana Okafor": "dana-real"})
	if login := who.login(linearUser{ID: "u-4", Name: "Sam Lee", Email: "sam@acme.example"}); login != "sam2" {
		t.Errorf("asked by email: %q", login)
	}
	if login := who.login(linearUser{ID: "u-2", Name: "Dana Okafor", GitHubUserID: "4242"}); login != "dana-real" {
		t.Errorf("asked by name: %q", login)
	}
}

func TestLinearPeopleByName(t *testing.T) {
	people := map[string]Person{
		"pnair":            {Name: "Priya Nair"},
		"acme-omar-haddad": {Name: "acme-omar-haddad"},
		"miatorres":        {Name: "miatorres"},
		"kofi-boateng":     {Name: "kofi-boateng"},
		"rsilva":           {Name: "rsilva"},
		"pat":              {Name: "pat"},
		"lee-park":         {Name: "lee-park"},
		"leepark":          {Name: "leepark"},
	}
	who := matchLinear(ghUser{Login: "me", Name: "Me"}, "u-me", people, nil)
	for _, c := range []struct{ name, email, want string }{
		// Linear shows the address of someone who gave no name, and the address reads as a name.
		{"priya.nair@acme.example", "priya.nair@acme.example", "pnair"},
		{"Pri", "priya_nair@acme.example", "pnair"},
		// Someone with no name on GitHub is found by the words of their login, or the login run together.
		{"Omar Haddad", "oh@acme.example", "acme-omar-haddad"},
		{"Mia Torres", "mia@acme.example", "miatorres"},
		{"Kofi Boateng", "kofi@acme.example", "kofi-boateng"},
		// An initial is not a name, one word run together may be anyone's, and two logins that read the same match neither.
		{"Rosa Silva", "rosa@acme.example", ""},
		{"Pat", "pat@acme.example", ""},
		{"Lee Park", "lee@acme.example", ""},
	} {
		if got := who.login(linearUser{ID: "u-x", Name: c.name, Email: c.email}); got != c.want {
			t.Errorf("%s <%s> = %q, want %q", c.name, c.email, got, c.want)
		}
	}
}

func TestLinearFailures(t *testing.T) {
	want := linearWant{teams: []string{"ENG"}, linked: map[string][]int{}}
	read := func() error {
		_, _, _, err := readLinear(context.Background(), "lin_api_test", want)
		return err
	}

	standIn(t, func(int, map[string]any) (int, string) { return 401, `{"errors": [{"message": "nope"}]}` })
	if err := read(); !errors.Is(err, errLinearRefused) {
		t.Errorf("HTTP 401: %v", err)
	}
	standIn(t, func(int, map[string]any) (int, string) {
		return 400, `{"errors": [{"message": "Authentication required", "extensions": {"code": "AUTHENTICATION_ERROR"}}]}`
	})
	if err := read(); !errors.Is(err, errLinearRefused) {
		t.Errorf("authentication error: %v", err)
	}
	standIn(t, func(int, map[string]any) (int, string) {
		return 400, `{"errors": [{"message": "Rate limit exceeded", "extensions": {"code": "RATELIMITED"}}]}`
	})
	if err := read(); err == nil || err.Error() != "Linear said: Rate limit exceeded" || strings.Contains(err.Error(), "lin_api_test") {
		t.Errorf("rate limit: %v", err)
	}
	standIn(t, func(int, map[string]any) (int, string) { return 502, `<html>bad gateway</html>` })
	if err := read(); err == nil || err.Error() != "Linear answered with HTTP 502" {
		t.Errorf("HTTP 502: %v", err)
	}

	// With no team to ask about, Linear is not asked.
	asked := standIn(t, func(int, map[string]any) (int, string) { return 500, "" })
	if issues, _, _, err := readLinear(context.Background(), "lin_api_test", linearWant{teams: []string{}}); err != nil || issues != nil || len(*asked) != 0 {
		t.Errorf("no teams: issues = %v, err = %v, asked %d times", issues, err, len(*asked))
	}
}
