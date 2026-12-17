package main

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestSavedTracker(t *testing.T) {
	view := &AllSnapshot{
		PRs: []AllPR{
			{PR: PR{Title: "ENG-12: Tell a failure from a refusal"}, Repo: "acme/app"},
			{PR: PR{Title: "ENG-99 Something no snapshot told of"}, Repo: "acme/app"},
			{PR: PR{Title: "ZZ-7: In a repository never opened"}, Repo: "acme/other"},
		},
		Notifications: []AllNotification{{Notification: Notification{Title: "ENG-13: Named by a notification"}, Repo: "acme/app"}},
	}
	snapshots := map[string]*Snapshot{"acme/app": {
		Tracker: &Tracker{Source: "linear", Teams: []string{"ENG"}},
		Issues: []Issue{
			{Key: "ENG-12", Title: "Twelve", State: "In Progress", URL: "https://linear.app/acme/issue/ENG-12/twelve", PRs: []int{4}},
			{Key: "ENG-13", Title: "Thirteen", State: "Todo", URL: "https://linear.app/acme/issue/ENG-13/thirteen"},
			{Key: "ENG-14", Title: "Named by no title", State: "Todo", URL: "https://linear.app/acme/issue/ENG-14/x"},
		},
	}}
	got := savedTracker(view, func(slug string) *Snapshot { return snapshots[slug] }, nil)
	if got == nil {
		t.Fatal("no tracker, want the one acme/app's snapshot has")
	}
	if got.Source != "linear" || !reflect.DeepEqual(got.Teams, []string{"ENG"}) {
		t.Errorf("source %q teams %v, want linear and ENG", got.Source, got.Teams)
	}
	if want := "https://linear.app/acme/issue/{id}"; got.IssueURL != want {
		t.Errorf("issue address %q, want %q", got.IssueURL, want)
	}
	var keys []string
	for _, issue := range got.Issues {
		keys = append(keys, issue.Key)
	}
	if want := []string{"ENG-12", "ENG-13"}; !reflect.DeepEqual(keys, want) {
		t.Errorf("issues %v, want %v: only the ones a title names", keys, want)
	}

	// A later reading from the tracker wins over the snapshot's, an earlier one does not, and one for a key no
	// snapshot told of is added.
	snapshots["acme/app"].Issues[0].UpdatedAt = "2026-12-01T00:00:00.000Z"
	snapshots["acme/app"].Issues[1].UpdatedAt = "2026-12-05T00:00:00.000Z"
	known := []Issue{
		{Key: "ENG-12", State: "Done", UpdatedAt: "2026-12-09T00:00:00.000Z"},
		{Key: "ENG-13", State: "Backlog", UpdatedAt: "2026-12-02T00:00:00.000Z"},
		{Key: "ENG-99", State: "In Review", UpdatedAt: "2026-12-09T00:00:00.000Z"},
		{Key: "ZZ-7", State: "Done", UpdatedAt: "2026-12-09T00:00:00.000Z"},
	}
	states := map[string]string{}
	for _, issue := range savedTracker(view, func(slug string) *Snapshot { return snapshots[slug] }, known).Issues {
		states[issue.Key] = issue.State
	}
	if want := map[string]string{"ENG-12": "Done", "ENG-13": "Todo", "ENG-99": "In Review"}; !reflect.DeepEqual(states, want) {
		t.Errorf("states %v, want %v", states, want)
	}

	if got := savedTracker(view, func(string) *Snapshot { return nil }, nil); got != nil {
		t.Errorf("tracker %+v with no snapshot saved, want none", got)
	}
}

func TestFreshIssues(t *testing.T) {
	view := &AllSnapshot{PRs: []AllPR{
		{PR: PR{Title: "ENG-12: One"}, Repo: "acme/app"},
		{PR: PR{Title: "ENG-70, ZZ-30: Two, and a key of no known team"}, Repo: "acme/app"},
	}}
	asked := standIn(t, func(int, map[string]any) (int, string) {
		return http.StatusOK, `{"data":{"viewer":{"id":"u"},"issues":{"pageInfo":{"hasNextPage":false},"nodes":[
			{"identifier":"ENG-12","title":"Twelve","url":"https://linear.app/acme/issue/ENG-12/twelve","updatedAt":"2026-12-09T00:00:00.000Z","state":{"name":"Done","type":"completed"}}]}}}`
	})
	issues, err := freshIssues(context.Background(), "lin_api_test", view, []string{"ENG"})
	if err != nil || len(issues) != 1 || issues[0].Key != "ENG-12" || issues[0].State != "Done" || issues[0].Stage != stageDone {
		t.Fatalf("issues %+v, error %v, want ENG-12 as done", issues, err)
	}
	// Only the named issues of the known team are asked for, and none of the team's other work.
	want := map[string]any{"or": []any{map[string]any{"and": []any{
		map[string]any{"team": map[string]any{"key": map[string]any{"eq": "ENG"}}},
		map[string]any{"number": map[string]any{"in": []any{float64(12), float64(70)}}},
	}}}}
	if got := (*asked)[0]["filter"]; !reflect.DeepEqual(got, want) {
		t.Errorf("asked for %v, want %v", got, want)
	}

	// With no title naming an issue of a known team, nothing is asked.
	before := len(*asked)
	if issues, err := freshIssues(context.Background(), "lin_api_test", view, []string{"QQ"}); err != nil || issues != nil || len(*asked) != before {
		t.Errorf("issues %v, error %v, %d asked, want nothing asked", issues, err, len(*asked)-before)
	}
}
