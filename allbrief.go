package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The view of all repositories has a briefing of its own, written the same
// way as a repository's: an agent reads a digest of the view through gh
// hud's MCP server, run as `gh hud mcp --all`, and saves a briefing the
// page shows beside its computed facts.

// allBriefingFile is where the view's briefing is kept, beside allFile.
const allBriefingFile = "all-briefing.json"

const allMCPInstructions = `gh hud shows one person what needs them across every GitHub repository they can see: their own open pull requests, the ones that ask for their review or their team's, and their notifications. The page's facts are computed; you add the reading.

To update it: call hud_digest, decide what most needs the viewer, then call hud_save_briefing once. Do not call GitHub yourself for this, and do not produce HTML or a page: the page renders your briefing.

The reader is looking across repositories. Say which thing matters first and why, and name the repository when the title does not make it obvious. In points and inbox write a pull request as owner/name#123: the page turns one that is a pull request in the digest into a link, and a bare #123 could be in any repository. Group what belongs together across repositories, such as the same change in several of them or one person waiting on the viewer in more than one place, rather than going through them one by one. A review asked of the viewer by name comes before one asked only of their team.

points are up to 4 open things that need the viewer, most urgent first. Their order is their rank: the page draws the first one strongest. Each has an action, the one thing the viewer should do: reply, review, fix, merge, close or look. The page draws the action as a mark in front of the line, so text names the thing and does not repeat the verb: write "Retry limit on webhook delivery #123", not "Review #123, which adds a retry limit". Do not write a headline. Set repo to the owner/name of the repository a point is about, and then text does not repeat it. Choose reply when someone is waiting on the viewer's words, such as a mention or a question. Set ref to the digest id of the pull request or notification a point is about, such as owner/name|pr:123: the page links the point to it, so text does not copy its title or the issue key in it.

Write for someone scanning. Every line is shown on a single line and cut off past its limit. Say what to do or what is notable, not what the page already shows (titles, counts, ages). Never mention work that is already merged or finished, or a notification about a pull request or issue that is closed or merged, in points: those are for what is still open and needs the viewer.

summaries say in one sentence what each open pull request in openPullRequestsToSummarize changes and why, from its description, so the viewer knows what it is without opening it. Do not restate the title: add what it leaves out, such as the cause, the effect or the approach. When something stands between it and merging, lead with that: the pull request in stackedOn, items under "Still to do", a "do not merge" note, a decision left open, or a step someone must do by hand before or after merging. Claim only what the description says: keep its hedges ("likely", "unproven"), and do not call something opt-in, a replacement or a fix unless it says so. Leave out any whose description says nothing the title does not.

inbox is one reading of the notifications: what in them needs the viewer, if anything, and what can wait.`

// AllDigest is the view's snapshot cut down to what an agent needs to write
// its briefing. Ids are the page's own: the repository in lower case, a bar,
// and the id within it, such as owner/name|pr:12. What the viewer marked done
// or snoozed, and has not changed since, is left out, as the page leaves it out.
type AllDigest struct {
	GeneratedAt    string           `json:"generatedAt"`
	Viewer         string           `json:"viewer"`
	PRs            []AllDigestPR    `json:"openPullRequests"`
	Notifications  []AllDigestNotif `json:"notificationsAboutMe"`
	SubscribedOnly int              `json:"notificationsSubscribedOnly"`
	Cleared        int              `json:"itemsTheViewerClearedOrSnoozed"`
	// Unreadable is how many pull requests GitHub found but would not show.
	Unreadable  int           `json:"pullRequestsGitHubWouldNotShow,omitempty"`
	ToSummarize []DigestAbout `json:"openPullRequestsToSummarize"`
	// NotSummarized is how many were left out of ToSummarize to keep the
	// digest within digestBudget.
	NotSummarized int `json:"openPullRequestsLeftOutOfSummariesForLength,omitempty"`
}

// digestBudget is the most the view's digest grows to by its summaries:
// well within maxDigestChars, the most a tool result may hold.
const digestBudget = 400000

type AllDigestPR struct {
	DigestPR
	Repo string `json:"repo"`
	// Asked is "yours" for the viewer's own, "you" when a review is asked of
	// them by name, and "team" when only of one of their teams.
	Asked string `json:"asked"`
}

type AllDigestNotif struct {
	DigestNotif
	Repo string `json:"repo"`
	// State is the pull request's or issue's: open, draft, merged or closed.
	State string `json:"state,omitempty"`
}

// allID is the page's id for something in a repository.
func allID(repo, id string) string { return strings.ToLower(repo) + "|" + id }

// markInEffect says a triage mark still hides its item, as the page decides:
// a snooze until its time, anything else until the item changes.
func markInEffect(raw json.RawMessage, updatedAt string, now time.Time) bool {
	var mark struct {
		S     string  `json:"s"`
		Stamp string  `json:"stamp"`
		Until float64 `json:"until"`
	}
	if json.Unmarshal(raw, &mark) != nil {
		return false
	}
	if mark.S == "snooze" {
		return mark.Until > float64(now.UnixMilli())
	}
	return mark.Stamp == updatedAt
}

func buildAllDigest(snapshot *AllSnapshot, marks map[string]map[string]json.RawMessage, now time.Time) AllDigest {
	digest := AllDigest{GeneratedAt: snapshot.GeneratedAt, Viewer: snapshot.Viewer.Login, Unreadable: snapshot.Unreadable,
		PRs: []AllDigestPR{}, Notifications: []AllDigestNotif{}, ToSummarize: []DigestAbout{}}
	cleared := func(repo, id, updatedAt string) bool {
		mark, ok := marks[strings.ToLower(repo)][id]
		return ok && markInEffect(mark, updatedAt, now)
	}
	// A pull request based on the branch of another in the same repository
	// cannot merge before it, as in a repository's digest. The base is not a
	// stack when it is where work lands: the default branch, or main or master,
	// the only release branches gh hud knows (see releaseBranch). And a
	// pull request from a fork has its head in another repository.
	byHead := map[string]string{}
	for _, pr := range snapshot.PRs {
		if !pr.CrossRepository {
			byHead[strings.ToLower(pr.Repo)+"\x00"+pr.Head] = allID(pr.Repo, "pr:"+itoa(pr.Number))
		}
	}
	stackedOn := func(pr AllPR) string {
		if pr.Base == pr.DefaultBranch || slices.Contains(releaseNames, pr.Base) {
			return ""
		}
		return byHead[strings.ToLower(pr.Repo)+"\x00"+pr.Base]
	}
	var asked, own []DigestAbout
	// Most recently changed first, which is also the order summaries go in.
	prs := slices.Clone(snapshot.PRs)
	sort.SliceStable(prs, func(a, b int) bool { return prs[a].UpdatedAt > prs[b].UpdatedAt })
	for _, pr := range prs {
		if cleared(pr.Repo, "pr:"+itoa(pr.Number), pr.UpdatedAt) {
			digest.Cleared++
			continue
		}
		id := allID(pr.Repo, "pr:"+itoa(pr.Number))
		shown := AllDigestPR{DigestPR: digestPR(pr.PR, now), Repo: pr.Repo, Asked: pr.Asked}
		shown.ID = id
		if shown.Asked == "" {
			shown.Asked = "yours"
		}
		digest.PRs = append(digest.PRs, shown)
		about := DigestAbout{ID: id, Title: pr.Title, Draft: pr.IsDraft, StackedOn: stackedOn(pr), Description: pr.Description}
		// One asked only of a team is the team's to read about.
		switch {
		case isDepsAuthor(pr.Author) || isSync(pr.PR, ""):
		case pr.Asked == "you":
			asked = append(asked, about)
		case pr.Asked == "":
			own = append(own, about)
		}
	}
	for _, n := range snapshot.Notifications {
		switch {
		case cleared(n.Repo, "notif:"+n.ID, n.UpdatedAt):
			digest.Cleared++
		case n.Reason == "subscribed":
			digest.SubscribedOnly++
		default:
			digest.Notifications = append(digest.Notifications, AllDigestNotif{
				DigestNotif: DigestNotif{ID: allID(n.Repo, "notif:"+n.ID), Reason: n.Reason, Unread: n.Unread, Title: truncate(n.Title, 110)},
				Repo:        n.Repo, State: n.State})
		}
	}
	// The digest must fit in one tool result. What is to summarize goes in,
	// asked of the viewer by name first, then their own most recently changed
	// first, until the digest reaches digestBudget; the rest is counted.
	size := 0
	if raw, err := json.Marshal(digest); err == nil {
		size = len(raw)
	}
	for _, about := range append(asked, own...) {
		raw, _ := json.Marshal(about)
		if size+len(raw) > digestBudget {
			digest.NotSummarized++
			continue
		}
		size += len(raw) + 1
		digest.ToSummarize = append(digest.ToSummarize, about)
	}
	return digest
}

type allBriefingInput struct {
	Headline string                  `json:"headline,omitempty" jsonschema:"no longer shown on the page: leave it out"`
	Points   []briefingPoint         `json:"points,omitempty" jsonschema:"up to 4 open things that need the viewer, most urgent first; their order is their rank. Each has an action, a text of at most 120 characters, the repo it is about as owner/name, and a ref: the digest id of the pull request or notification it is about, such as owner/name|pr:123"`
	Items    map[string]briefingItem `json:"items,omitempty" jsonschema:"keyed by an id from the digest, such as owner/name|pr:123 or owner/name|notif:456"`
	Summary  map[string]string       `json:"summaries,omitempty" jsonschema:"keyed by an id from openPullRequestsToSummarize: what it changes and why in one sentence that does not repeat the title, leading with whatever blocks its merge, at most 120 characters"`
	Inbox    string                  `json:"inbox,omitempty" jsonschema:"one reading of the notifications, at most 170 characters"`
	Author   string                  `json:"writtenBy,omitempty" jsonschema:"your name as an agent, for the provenance line, at most 60 characters"`
}

// storedAllBriefing is the file the page reads. Viewer is the account it was
// written for: after `gh auth switch` it is not shown.
type storedAllBriefing struct {
	WrittenAt string                  `json:"writtenAt"`
	WrittenBy string                  `json:"writtenBy"`
	Snapshot  string                  `json:"snapshot"`
	Viewer    string                  `json:"viewer"`
	Headline  string                  `json:"headline"`
	Points    []briefingPoint         `json:"points"`
	Items     map[string]briefingItem `json:"items"`
	Summary   map[string]string       `json:"summaries"`
	Inbox     string                  `json:"inbox"`
}

// checkAllBriefing returns every reason the briefing cannot be shown as
// written, with the same limits as a repository's.
func checkAllBriefing(in allBriefingInput, snapshot *AllSnapshot) []string {
	problems := []string{}
	tooLong(&problems, "headline", in.Headline, maxHeadline)
	tooLong(&problems, "writtenBy", in.Author, maxAuthor)
	tooLong(&problems, "inbox", in.Inbox, maxNote)
	problems = append(problems, checkPoints(in.Points)...)
	repos := map[string]bool{}
	for _, pr := range snapshot.PRs {
		repos[pr.Repo] = true
	}
	for _, n := range snapshot.Notifications {
		repos[n.Repo] = true
	}
	for index, point := range in.Points {
		if point.Repo != "" && !repos[point.Repo] {
			problems = append(problems, fmt.Sprintf("points[%d].repo %q is not a repository in the digest: use owner/name as the digest gives it", index, point.Repo))
		}
	}
	known := map[string]bool{}
	for _, pr := range snapshot.PRs {
		known[allID(pr.Repo, "pr:"+itoa(pr.Number))] = true
	}
	for _, n := range snapshot.Notifications {
		known[allID(n.Repo, "notif:"+n.ID)] = true
	}
	problems = append(problems, checkPointRefs(in.Points, known, "owner/name|pr:123")...)
	for _, id := range sortedIDs(in.Items) {
		if !known[id] {
			problems = append(problems, fmt.Sprintf("items[%q] is not an open item in the digest: use an id as the digest gives it, such as owner/name|pr:123", id))
		}
		tooLong(&problems, fmt.Sprintf("items[%q].why", id), in.Items[id].Why, maxWhy)
	}
	for _, id := range sortedIDs(in.Summary) {
		if !known[id] || !strings.Contains(id, "|pr:") {
			problems = append(problems, fmt.Sprintf("summaries[%q] is not an open pull request in the digest: use an id from openPullRequestsToSummarize", id))
		}
		tooLong(&problems, fmt.Sprintf("summaries[%q]", id), in.Summary[id], maxSummary)
	}
	return problems
}

func sortedIDs[V any](entries map[string]V) []string {
	ids := make([]string, 0, len(entries))
	for id := range entries {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func readAllBriefing() (*storedAllBriefing, []byte) {
	raw, err := os.ReadFile((&Store{dir: rootDir()}).path(allBriefingFile))
	if err != nil {
		return nil, nil
	}
	var briefing storedAllBriefing
	if json.Unmarshal(raw, &briefing) != nil {
		return nil, nil
	}
	return &briefing, raw
}

// allBriefingAt is when the view's briefing was last saved, for any account:
// a briefing run has worked only if it moves.
func allBriefingAt() string {
	if briefing, _ := readAllBriefing(); briefing != nil {
		return briefing.WrittenAt
	}
	return ""
}

// viewersAllBriefing is the view's briefing, and its file, when it was written
// for the account gh signs in with now.
func viewersAllBriefing(ctx context.Context) (*storedAllBriefing, []byte) {
	briefing, raw := readAllBriefing()
	if briefing == nil || !isViewer(ctx, briefing.Viewer) {
		return nil, nil
	}
	return briefing, raw
}

// runAllMCP is runMCP for the view of all repositories: the same two tools,
// with the view's digest and briefing.
func runAllMCP(process context.Context) error {
	server := mcp.NewServer(&mcp.Implementation{Name: "gh-hud", Version: version}, &mcp.ServerOptions{Instructions: allMCPInstructions})
	// As in runMCP: the snapshot the agent last read a digest of.
	var read digested[AllSnapshot]

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_digest",
		Meta:        mcp.Meta{"anthropic/maxResultSizeChars": maxDigestChars},
		Description: "Read what needs the signed-in GitHub user across every repository they can see: their open pull requests changed in the last 90 days, open pull requests that ask for their review or their team's, and their notifications, leaving out what they marked done or snoozed. Call this before hud_save_briefing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in digestInput) (*mcp.CallToolResult, AllDigest, error) {
		snapshot, _ := viewersAll(ctx)
		stale := snapshot == nil || snapshot.PRsAsOf == "" || snapshot.NotificationsAsOf == ""
		if !stale {
			at, err := time.Parse(time.RFC3339, snapshot.GeneratedAt)
			stale = err != nil || time.Since(at) > 15*time.Minute
		}
		if stale || in.Refresh {
			var err error
			if snapshot, err = collectAll(ctx, func(string) {}); err != nil {
				return nil, AllDigest{}, err
			}
		}
		read.set(snapshot)
		return nil, buildAllDigest(snapshot, folderMarks(), time.Now()), nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_save_briefing",
		Description: "Save the briefing the page shows beside its computed facts. It replaces the previous briefing. Lines over their limit, and ids that are not in the digest, are refused with the list of what to fix.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in allBriefingInput) (*mcp.CallToolResult, briefingSaved, error) {
		snapshot, _ := viewersAll(ctx)
		if snapshot == nil {
			return nil, briefingSaved{}, fmt.Errorf("no snapshot yet: call hud_digest first")
		}
		if problems := checkAllBriefing(in, snapshot); len(problems) > 0 {
			return nil, briefingSaved{}, fmt.Errorf("briefing not saved:\n- %s", strings.Join(problems, "\n- "))
		}
		stored := storedAllBriefing{
			WrittenAt: time.Now().UTC().Format(time.RFC3339), WrittenBy: in.Author, Snapshot: snapshot.GeneratedAt, Viewer: snapshot.Viewer.Login,
			Headline: in.Headline, Points: in.Points, Items: in.Items, Summary: in.Summary, Inbox: in.Inbox,
		}
		if stored.WrittenBy == "" {
			stored.WrittenBy = "an agent"
		}
		if stored.Points == nil {
			stored.Points = []briefingPoint{}
		}
		if stored.Items == nil {
			stored.Items = map[string]briefingItem{}
		}
		if stored.Summary == nil {
			stored.Summary = map[string]string{}
		}
		raw, err := json.MarshalIndent(stored, "", "  ")
		if err != nil {
			return nil, briefingSaved{}, err
		}
		root := &Store{dir: rootDir()}
		if err := root.write(allBriefingFile, raw); err != nil {
			return nil, briefingSaved{}, err
		}
		// What it was written from, for telling later how much has changed.
		from := read.get()
		if from == nil || from.Viewer.Login != snapshot.Viewer.Login {
			from = snapshot
		}
		now := allBriefingFacts(from)
		// The briefing is saved either way (see runMCP).
		if err := saveBriefed(root, allBriefedFile, stored.WrittenAt, stored.Viewer, now); err != nil {
			fmt.Fprintln(os.Stderr, "gh hud: cannot save what the briefing was written from:", err)
		}
		return nil, briefingSaved{Saved: true, Snapshot: snapshot.GeneratedAt, Path: root.path(allBriefingFile)}, nil
	})

	return server.Run(process, &mcp.StdioTransport{})
}

// printAllDigest is `gh hud digest --all`: the view's digest, collected
// first when there is no snapshot of the view for this account yet.
func printAllDigest(ctx context.Context) error {
	snapshot, _ := viewersAll(ctx)
	if snapshot == nil || snapshot.PRsAsOf == "" || snapshot.NotificationsAsOf == "" {
		var err error
		if snapshot, err = collectAll(ctx, func(string) {}); err != nil {
			return err
		}
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(buildAllDigest(snapshot, folderMarks(), time.Now()))
}
