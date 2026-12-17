package main

import (
	"encoding/json"
	"regexp"
	"sort"
	"time"
)

// wideFailure is how many open pull requests must share a failing check
// before it reads as a shared problem and not one change's. The page uses
// the same number.
const wideFailure = 5

// Digest is the snapshot cut down to what an agent needs to write a briefing:
// about ten thousand tokens in place of the full snapshot's hundred thousand.
// Most of it is each person's pull request titles, which is what the agent
// groups into streams.
type Digest struct {
	Repo            string         `json:"repo"`
	GeneratedAt     string         `json:"generatedAt"`
	Viewer          string         `json:"viewer"`
	Mine            []DigestPR     `json:"myOpenPullRequests"`
	ReviewRequested []DigestPR     `json:"waitingOnMyReview"`
	TouchingMine    []DigestPR     `json:"othersChangingFilesILastEdited"`
	Notifications   []DigestNotif  `json:"notificationsAboutMe"`
	SubscribedOnly  int            `json:"notificationsSubscribedOnly"`
	OpenTotal       int            `json:"openPullRequests"`
	FailingTotal    int            `json:"openPullRequestsWithFailingChecks"`
	WideFailures    []CheckCount   `json:"checksFailingOnManyPullRequests"`
	People          []DigestPerson `json:"people"`
	Workflows       []DigestFlow   `json:"workflows"`
	Release         DigestRelease  `json:"release"`
	Cleared         []string       `json:"itemsTheViewerAlreadyClearedOrSnoozed"`
	ToSummarize     []DigestAbout  `json:"openPullRequestsToSummarize"`
}

type DigestPR struct {
	ID                string   `json:"id"`
	Title             string   `json:"title"`
	Author            string   `json:"author"`
	Draft             bool     `json:"draft,omitempty"`
	OpenDays          int      `json:"openDays"`
	QuietDays         int      `json:"daysSinceUpdate"`
	ReviewDecision    string   `json:"reviewDecision,omitempty"`
	Requested         []string `json:"reviewersRequested,omitempty"`
	UnresolvedThreads int      `json:"unresolvedThreads,omitempty"`
	FailedChecks      []string `json:"failedChecks,omitempty"`
	PendingChecks     int      `json:"pendingChecks,omitempty"`
	Conflicts         bool     `json:"conflicts,omitempty"`
	Lines             int      `json:"linesChanged"`
	MyFiles           int      `json:"filesILastEdited,omitempty"`
	TrackerKeys       []string `json:"trackerKeys,omitempty"`
}

// DigestAbout is an open pull request with what its author wrote about it, for
// the agent's one-sentence summary. Dependency updates and branch syncs are
// left out: their titles already say everything.
type DigestAbout struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Draft bool   `json:"draft,omitempty"`
	// StackedOn is the open pull request whose branch this one is based on, or
	// the branch itself when no open pull request has it: either way it cannot
	// merge into the default branch until that one does.
	StackedOn   string `json:"stackedOn,omitempty"`
	Description string `json:"description,omitempty"`
}

type DigestNotif struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
	Unread bool   `json:"unread,omitempty"`
	Title  string `json:"title"`
}

type CheckCount struct {
	Name  string `json:"name"`
	Count int    `json:"pullRequests"`
}

type DigestPerson struct {
	Login   string       `json:"login"`
	Name    string       `json:"name"`
	Viewer  bool         `json:"isViewer,omitempty"`
	Merged  int          `json:"mergedLast7Days"`
	Open    int          `json:"open"`
	Reviews int          `json:"reviewsLast7Days"`
	Work    []DigestWork `json:"pullRequests"`
}

// DigestWork is one pull request in a person's list: enough to tell what it
// was about and when, and the id a stream refers to it by.
type DigestWork struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Merged string `json:"merged,omitempty"`
	Opened string `json:"opened,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
}

// The digest is bounded on a repository of any size: the busiest people, and
// each one's most recent work.
const (
	digestPeople = 20
	digestWork   = 50
)

// dateOf keeps the day of an RFC 3339 time, which is all a title needs beside it.
func dateOf(at string) string {
	if len(at) >= 10 {
		return at[:10]
	}
	return at
}

type DigestFlow struct {
	Name   string `json:"name"`
	Runs   int    `json:"runs"`
	Failed int    `json:"failed"`
}

type DigestRelease struct {
	LatestTag      string `json:"latestTag,omitempty"`
	LatestAt       string `json:"latestPublishedAt,omitempty"`
	AheadOfRelease *int   `json:"commitsNotYetReleased,omitempty"`
	OpenReleasePR  string `json:"openReleasePullRequest,omitempty"`
}

func daysBetween(from string, to time.Time) int {
	at, err := time.Parse(time.RFC3339, from)
	if err != nil {
		return 0
	}
	return int(to.Sub(at).Hours() / 24)
}

func digestPR(pr PR, now time.Time) DigestPR {
	out := DigestPR{
		ID: "pr:" + itoa(pr.Number), Title: truncate(pr.Title, 110), Author: pr.Author, Draft: pr.IsDraft,
		OpenDays: daysBetween(pr.CreatedAt, now), QuietDays: daysBetween(pr.UpdatedAt, now),
		Requested: pr.Requested, UnresolvedThreads: pr.UnresolvedThreads, Conflicts: pr.Mergeable == "CONFLICTING",
		Lines: pr.Additions + pr.Deletions, MyFiles: len(pr.TouchesMine), TrackerKeys: pr.Linear,
	}
	if pr.ReviewDecision != nil {
		out.ReviewDecision = *pr.ReviewDecision
	}
	if pr.Checks != nil {
		out.PendingChecks = pr.Checks.Pending
		// A check can report once per trigger; the name once is enough.
		for _, check := range pr.Checks.Failed {
			if len(out.FailedChecks) < 5 && !contains(out.FailedChecks, check.Name) {
				out.FailedChecks = append(out.FailedChecks, check.Name)
			}
		}
	}
	return out
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// These match isDeps and isSync in web/index.html.
var depsAuthor = regexp.MustCompile(`(?i)^(dependabot|renovate)(\[bot\])?$`)
var syncTitle = regexp.MustCompile(`(?i)^main\s*-+>|sync main`)

func isDepsAuthor(login string) bool { return depsAuthor.MatchString(login) }

func isSync(pr PR, release string) bool { return pr.Base == release || syncTitle.MatchString(pr.Title) }

func buildDigest(snapshot *Snapshot, stateJSON []byte) Digest {
	now, err := time.Parse(time.RFC3339, snapshot.GeneratedAt)
	if err != nil {
		now = time.Now()
	}
	me := snapshot.Viewer.Login
	weekAgo := now.AddDate(0, 0, -7)
	digest := Digest{
		Repo: snapshot.Repo, GeneratedAt: snapshot.GeneratedAt, Viewer: me,
		Mine: []DigestPR{}, ReviewRequested: []DigestPR{}, TouchingMine: []DigestPR{},
		Notifications: []DigestNotif{}, WideFailures: []CheckCount{}, People: []DigestPerson{},
		Workflows: []DigestFlow{}, Cleared: []string{}, ToSummarize: []DigestAbout{}, OpenTotal: len(snapshot.OpenPRs),
	}

	byHead := map[string]int{}
	for _, pr := range snapshot.OpenPRs {
		byHead[pr.Head] = pr.Number
	}
	stackedOn := func(pr PR) string {
		if pr.Base == snapshot.Branches.Default || pr.Base == snapshot.Branches.Release {
			return ""
		}
		if number, ok := byHead[pr.Base]; ok {
			return "pr:" + itoa(number)
		}
		return pr.Base
	}

	working := map[string]bool{}
	for _, list := range [][]PR{snapshot.OpenPRs, snapshot.MergedPRs} {
		for _, pr := range list {
			if !isDepsAuthor(pr.Author) && !isSync(pr, snapshot.Branches.Release) {
				working[pr.Author] = true
			}
		}
	}

	failing := map[string]int{}
	people := map[string]*DigestPerson{}
	person := func(login string) *DigestPerson {
		if people[login] == nil {
			name := login
			if known, ok := snapshot.People[login]; ok {
				// An app account is on the team when it opens work of its own, as an agent does. One that only opens dependency updates or branch syncs is not, as on the page.
				if known.Bot && !working[login] {
					return &DigestPerson{}
				}
				name = known.Name
			}
			people[login] = &DigestPerson{Login: login, Name: name, Work: []DigestWork{}}
		}
		return people[login]
	}

	for _, pr := range snapshot.OpenPRs {
		if pr.Checks != nil && len(pr.Checks.Failed) > 0 {
			digest.FailingTotal++
			for _, check := range pr.Checks.Failed {
				failing[check.Name]++
			}
		}
		if !isDepsAuthor(pr.Author) && !isSync(pr, snapshot.Branches.Release) {
			digest.ToSummarize = append(digest.ToSummarize, DigestAbout{ID: "pr:" + itoa(pr.Number), Title: pr.Title, Draft: pr.IsDraft, StackedOn: stackedOn(pr), Description: pr.Description})
		}
		author := person(pr.Author)
		author.Open++
		author.Work = append(author.Work, DigestWork{ID: "pr:" + itoa(pr.Number), Title: truncate(pr.Title, 90), Opened: dateOf(pr.CreatedAt), Draft: pr.IsDraft})
		switch {
		case pr.Author == me:
			digest.Mine = append(digest.Mine, digestPR(pr, now))
		case contains(pr.Requested, me) && !pr.IsDraft:
			digest.ReviewRequested = append(digest.ReviewRequested, digestPR(pr, now))
		case len(pr.TouchesMine) > 0 && !pr.IsDraft:
			digest.TouchingMine = append(digest.TouchingMine, digestPR(pr, now))
		}
	}
	for name, count := range failing {
		if count >= wideFailure {
			digest.WideFailures = append(digest.WideFailures, CheckCount{Name: name, Count: count})
		}
	}
	sort.Slice(digest.WideFailures, func(a, b int) bool { return digest.WideFailures[a].Count > digest.WideFailures[b].Count })

	for _, pr := range snapshot.MergedPRs {
		// A merge into the release branch is the release itself, not someone's work.
		if pr.Base != snapshot.Branches.Release {
			author := person(pr.Author)
			author.Work = append(author.Work, DigestWork{ID: "pr:" + itoa(pr.Number), Title: truncate(pr.Title, 90), Merged: dateOf(pr.MergedAt)})
			if mergedAt, err := time.Parse(time.RFC3339, pr.MergedAt); err == nil && mergedAt.After(weekAgo) {
				author.Merged++
			}
		}
		for _, review := range pr.Reviews {
			if at, err := time.Parse(time.RFC3339, review.At); err == nil && at.After(weekAgo) {
				person(review.Login).Reviews++
			}
		}
	}
	for _, entry := range people {
		if len(entry.Work) == 0 && entry.Reviews == 0 {
			continue
		}
		// The viewer is one of the people: the roster shows them beside everyone else.
		entry.Viewer = entry.Login == me
		// Newest first, whether that is the day it merged or the day it was opened.
		sort.SliceStable(entry.Work, func(a, b int) bool {
			return entry.Work[a].Merged+entry.Work[a].Opened > entry.Work[b].Merged+entry.Work[b].Opened
		})
		if len(entry.Work) > digestWork {
			entry.Work = entry.Work[:digestWork]
		}
		digest.People = append(digest.People, *entry)
	}
	sort.Slice(digest.People, func(a, b int) bool {
		left, right := digest.People[a], digest.People[b]
		if left.Merged != right.Merged {
			return left.Merged > right.Merged
		}
		if len(left.Work) != len(right.Work) {
			return len(left.Work) > len(right.Work)
		}
		return left.Login < right.Login
	})
	if len(digest.People) > digestPeople {
		digest.People = digest.People[:digestPeople]
	}

	for _, notification := range snapshot.Notifications {
		if notification.Reason == "subscribed" {
			digest.SubscribedOnly++
			continue
		}
		digest.Notifications = append(digest.Notifications, DigestNotif{ID: "notif:" + notification.ID,
			Reason: notification.Reason, Unread: notification.Unread, Title: truncate(notification.Title, 110)})
	}

	for _, workflow := range snapshot.CI {
		flow := DigestFlow{Name: workflow.Name, Runs: len(workflow.Runs)}
		for _, run := range workflow.Runs {
			if run.Conclusion == "failure" || run.Conclusion == "timed_out" || run.Conclusion == "startup_failure" {
				flow.Failed++
			}
		}
		digest.Workflows = append(digest.Workflows, flow)
	}

	if len(snapshot.Releases) > 0 {
		digest.Release.LatestTag = snapshot.Releases[0].Tag
		digest.Release.LatestAt = snapshot.Releases[0].PublishedAt
	}
	digest.Release.AheadOfRelease = snapshot.AheadOfRelease
	for _, pr := range snapshot.OpenPRs {
		if snapshot.Branches.Release != "" && pr.Base == snapshot.Branches.Release {
			digest.Release.OpenReleasePR = "pr:" + itoa(pr.Number)
		}
	}

	var state struct {
		Triage map[string]json.RawMessage `json:"triage"`
	}
	_ = json.Unmarshal(stateJSON, &state)
	for id := range state.Triage {
		digest.Cleared = append(digest.Cleared, id)
	}
	sort.Strings(digest.Cleared)
	return digest
}
