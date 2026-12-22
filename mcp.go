package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const mcpInstructions = `gh hud shows one person a dashboard for a GitHub repository. The dashboard's facts are computed; you add the reading.

To update it: call hud_digest, decide what most needs the viewer, then call hud_save_briefing once. Do not call GitHub yourself for this, and do not produce HTML or a page: the dashboard renders your briefing.

points are up to 4 open things that need the viewer, most urgent first. Their order is their rank: the page draws the first one strongest. Each has an action, the one thing the viewer should do: reply, review, fix, merge, close or look. The page draws the action as a mark in front of the line, so text names the thing and does not repeat the verb: write "Retry limit on webhook delivery #123", not "Review #123, which adds a retry limit". Do not write a headline for Focus. Choose reply when someone is waiting on the viewer's words, such as a mention or a question. Set ref to the digest id of the pull request or notification a point is about, such as pr:123 or notif:456: the page links the point to it, so text does not copy its title or the issue key in it.

Write for someone scanning. Every line is shown on a single line and cut off past its limit. Say what to do or what is notable, not what the dashboard already shows (titles, counts, ages). Never mention work that is already merged or finished in points: those are for what is still open and needs the viewer.

summaries say in one sentence what each open pull request in openPullRequestsToSummarize changes and why, from its description, so the viewer knows what it is without opening it. Do not restate the title: add what it leaves out, such as the cause, the effect or the approach. When something stands between it and merging, lead with that: the pull request in stackedOn, items under "Still to do", a "do not merge" note, a decision left open, or a step someone must do by hand before or after merging. Claim only what the description says: keep its hedges ("likely", "unproven"), and do not call something opt-in, a replacement or a fix unless it says so. Leave out any whose description says nothing the title does not.

streams is where finished work belongs. For each person in the digest, the viewer included, group their pullRequests into the few areas of work they fall into, so the viewer sees what someone has been on without reading titles. Name the area, not a pull request: a feature, a system, or a kind of work, such as "Search filters", "Import failures" or "Bug fixes". Put the stream they are most on first. Leave out branch syncs and anything that fits nowhere: the dashboard lists those as ungrouped.`

// Limits match what the page can show on one line. Refusing a long line makes
// the agent rewrite it, which reads better than the page cutting it off.
const (
	maxHeadline = 140
	maxPoint    = 120
	maxPoints   = 4
	maxWhy      = 140
	maxPerson   = 90
	maxStream   = 40
	maxStreams  = 5
	maxNote     = 170
	maxSummary  = 120
	maxAuthor   = 60
)

// maxDigestChars is the most Claude Code lets a tool ask for.
const maxDigestChars = 500000

// digested holds the snapshot a digest was last read from, for the tool
// that saves a briefing in the same session.
type digested[T any] struct {
	mu   sync.Mutex
	from *T
}

func (d *digested[T]) set(from *T) {
	d.mu.Lock()
	d.from = from
	d.mu.Unlock()
}

func (d *digested[T]) get() *T {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.from
}

type digestInput struct {
	Refresh bool `json:"refresh,omitempty" jsonschema:"collect from GitHub again first, even if the snapshot is recent; takes up to a minute"`
}

type briefingItem struct {
	Rank int    `json:"rank,omitempty" jsonschema:"1 is the most urgent; leave out for items that need no place in the order"`
	Why  string `json:"why" jsonschema:"the next step or the reason it matters, at most 140 characters"`
}

// briefingStream is one area of a person's work. The agent only names it and
// says which pull requests belong; the page counts and dates them itself.
type briefingStream struct {
	Name string   `json:"name" jsonschema:"the area of work in a few words, at most 40 characters"`
	PRs  []string `json:"pullRequests" jsonschema:"ids from that person's pullRequests in the digest, such as pr:123"`
}

type briefingInput struct {
	Headline string                      `json:"headline,omitempty" jsonschema:"no longer shown on the Focus tab: leave it out"`
	Points   []briefingPoint             `json:"points,omitempty" jsonschema:"up to 4 open things that need the viewer, most urgent first; their order is their rank. Each has an action, a text of at most 120 characters, and a ref: the digest id of the pull request or notification it is about, such as pr:123"`
	Pulse    string                      `json:"pulse,omitempty" jsonschema:"one sentence opening the Pulse tab: what the team is mostly working on this week, at most 140 characters"`
	Items    map[string]briefingItem     `json:"items,omitempty" jsonschema:"keyed by an id from the digest, such as pr:123 or notif:456"`
	People   map[string]string           `json:"people,omitempty" jsonschema:"keyed by login from the digest: what that person is working on, at most 90 characters"`
	Streams  map[string][]briefingStream `json:"streams,omitempty" jsonschema:"keyed by login from the digest: up to 5 areas that person's pull requests fall into, each pull request in at most one"`
	Summary  map[string]string           `json:"summaries,omitempty" jsonschema:"keyed by an id from openPullRequestsToSummarize: what it changes and why in one sentence that does not repeat the title, leading with whatever blocks its merge, at most 120 characters"`
	CI       string                      `json:"ci,omitempty" jsonschema:"one reading of CI health, at most 170 characters"`
	Release  string                      `json:"release,omitempty" jsonschema:"one reading of where the next release stands, at most 170 characters"`
	Inbox    string                      `json:"inbox,omitempty" jsonschema:"one reading of the notifications, at most 170 characters"`
	Author   string                      `json:"writtenBy,omitempty" jsonschema:"your name as an agent, for the provenance line, at most 60 characters"`
}

type briefingSaved struct {
	Saved    bool   `json:"saved"`
	Snapshot string `json:"snapshot"`
	Path     string `json:"path"`
}

// storedBriefing is the file the page reads. Viewer is the account it was
// written for: after `gh auth switch` it is not shown.
type storedBriefing struct {
	WrittenAt string                      `json:"writtenAt"`
	WrittenBy string                      `json:"writtenBy"`
	Snapshot  string                      `json:"snapshot"`
	Viewer    string                      `json:"viewer"`
	Headline  string                      `json:"headline"`
	Points    []briefingPoint             `json:"points"`
	Pulse     string                      `json:"pulse"`
	Items     map[string]briefingItem     `json:"items"`
	People    map[string]string           `json:"people"`
	Streams   map[string][]briefingStream `json:"streams"`
	Summary   map[string]string           `json:"summaries"`
	CI        string                      `json:"ci"`
	Release   string                      `json:"release"`
	Inbox     string                      `json:"inbox"`
}

// briefingPoint is one open thing that needs the viewer. Its place in the
// list is its rank. Action is what the viewer should do about it, which the
// page draws as a mark; Repo is used only by the view of all repositories.
// Ref is the digest's id for the pull request or notification the point is
// about, which the page links the point to, so a point about a pull request
// leads there and not to whatever its words happen to name.
type briefingPoint struct {
	Action string `json:"action,omitempty"`
	Text   string `json:"text"`
	Repo   string `json:"repo,omitempty"`
	Ref    string `json:"ref,omitempty"`
}

// checkPointRefs returns the points whose ref is not an id the digest gave.
func checkPointRefs(points []briefingPoint, known map[string]bool, example string) []string {
	problems := []string{}
	for index, point := range points {
		if point.Ref != "" && !known[point.Ref] {
			problems = append(problems, fmt.Sprintf("points[%d].ref %q is not an open item in the digest: use an id as the digest gives it, such as %s, or leave it out", index, point.Ref, example))
		}
	}
	return problems
}

// pointActions is the set of actions a point may ask for.
var pointActions = []string{"reply", "review", "fix", "merge", "close", "look"}

// UnmarshalJSON also takes a bare string, as the text of a point with no
// action: briefings saved before points had one, and agents still on the old
// instructions, write them that way.
func (p *briefingPoint) UnmarshalJSON(data []byte) error {
	var text string
	if json.Unmarshal(data, &text) == nil {
		*p = briefingPoint{Text: text}
		return nil
	}
	type plain briefingPoint
	var object plain
	if err := json.Unmarshal(data, &object); err != nil {
		return err
	}
	*p = briefingPoint(object)
	return nil
}

// checkPoints returns what is wrong with a briefing's points, apart from
// their repositories, which only the view of all repositories has.
func checkPoints(points []briefingPoint) []string {
	problems := []string{}
	if len(points) > maxPoints {
		problems = append(problems, fmt.Sprintf("%d points; the limit is %d", len(points), maxPoints))
	}
	for index, point := range points {
		label := fmt.Sprintf("points[%d]", index)
		if strings.TrimSpace(point.Text) == "" {
			problems = append(problems, label+".text is required")
		}
		tooLong(&problems, label+".text", point.Text, maxPoint)
		if point.Action != "" && !slices.Contains(pointActions, point.Action) {
			problems = append(problems, fmt.Sprintf("%s.action %q is not one of %s", label, point.Action, strings.Join(pointActions, ", ")))
		}
	}
	return problems
}

func tooLong(problems *[]string, label, text string, limit int) {
	if length := utf8.RuneCountInString(text); length > limit {
		*problems = append(*problems, fmt.Sprintf("%s is %d characters; the limit is %d", label, length, limit))
	}
}

// checkBriefing returns every reason the briefing cannot be shown as written.
func checkBriefing(in briefingInput, snapshot *Snapshot) []string {
	problems := []string{}
	tooLong(&problems, "headline", in.Headline, maxHeadline)
	tooLong(&problems, "writtenBy", in.Author, maxAuthor)
	tooLong(&problems, "pulse", in.Pulse, maxHeadline)
	tooLong(&problems, "ci", in.CI, maxNote)
	tooLong(&problems, "release", in.Release, maxNote)
	tooLong(&problems, "inbox", in.Inbox, maxNote)
	problems = append(problems, checkPoints(in.Points)...)

	known := map[string]bool{}
	for _, pr := range snapshot.OpenPRs {
		known["pr:"+itoa(pr.Number)] = true
	}
	for _, notification := range snapshot.Notifications {
		known["notif:"+notification.ID] = true
	}
	problems = append(problems, checkPointRefs(in.Points, known, "pr:123")...)
	ids := make([]string, 0, len(in.Items))
	for id := range in.Items {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if !known[id] {
			problems = append(problems, fmt.Sprintf("items[%q] is not an open item in the snapshot", id))
		}
		tooLong(&problems, fmt.Sprintf("items[%q].why", id), in.Items[id].Why, maxWhy)
	}
	logins := make([]string, 0, len(in.People))
	for login := range in.People {
		logins = append(logins, login)
	}
	sort.Strings(logins)
	for _, login := range logins {
		if _, ok := snapshot.People[login]; !ok {
			problems = append(problems, fmt.Sprintf("people[%q] is not a login in the snapshot", login))
		}
		tooLong(&problems, fmt.Sprintf("people[%q]", login), in.People[login], maxPerson)
	}
	ids = ids[:0]
	for id := range in.Summary {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if !known[id] || !strings.HasPrefix(id, "pr:") {
			problems = append(problems, fmt.Sprintf("summaries[%q] is not an open pull request in the snapshot", id))
		}
		tooLong(&problems, fmt.Sprintf("summaries[%q]", id), in.Summary[id], maxSummary)
	}
	return append(problems, checkStreams(in.Streams, snapshot)...)
}

// checkStreams holds the agent to the snapshot: a stream can only name pull
// requests that exist and that its person wrote, each of them once.
func checkStreams(streams map[string][]briefingStream, snapshot *Snapshot) []string {
	problems := []string{}
	author := map[string]string{}
	for _, pr := range snapshot.OpenPRs {
		author["pr:"+itoa(pr.Number)] = pr.Author
	}
	for _, pr := range snapshot.MergedPRs {
		author["pr:"+itoa(pr.Number)] = pr.Author
	}
	logins := make([]string, 0, len(streams))
	for login := range streams {
		logins = append(logins, login)
	}
	sort.Strings(logins)
	for _, login := range logins {
		label := fmt.Sprintf("streams[%q]", login)
		if _, ok := snapshot.People[login]; !ok {
			problems = append(problems, label+" is not a login in the snapshot")
			continue
		}
		if len(streams[login]) > maxStreams {
			problems = append(problems, fmt.Sprintf("%s has %d streams; the limit is %d", label, len(streams[login]), maxStreams))
		}
		names := map[string]bool{}
		placed := map[string]string{}
		for index, stream := range streams[login] {
			label := fmt.Sprintf("%s[%d]", label, index)
			name := strings.TrimSpace(stream.Name)
			switch {
			case name == "":
				problems = append(problems, label+".name is required")
			case names[strings.ToLower(name)]:
				problems = append(problems, fmt.Sprintf("%s.name %q is used twice", label, name))
			}
			names[strings.ToLower(name)] = true
			tooLong(&problems, label+".name", stream.Name, maxStream)
			if len(stream.PRs) == 0 {
				problems = append(problems, label+" has no pull requests")
			}
			for _, id := range stream.PRs {
				switch by, known := author[id]; {
				case !known:
					problems = append(problems, fmt.Sprintf("%s: %s is not a pull request in the snapshot", label, id))
				case by != login:
					problems = append(problems, fmt.Sprintf("%s: %s was written by %s", label, id, by))
				case placed[id] != "":
					problems = append(problems, fmt.Sprintf("%s: %s is already in %q", label, id, placed[id]))
				default:
					placed[id] = name
				}
			}
		}
	}
	return problems
}

func runMCP(process context.Context, repoFlag string) error {
	// The repository is resolved on each call, so a server left running picks
	// up whichever repository the dashboard was last opened for.
	open := func(ctx context.Context) (Repo, *Store, error) {
		repo, err := resolveRepo(ctx, repoFlag, true)
		if err != nil {
			return Repo{}, nil, err
		}
		store, err := openStore(repo)
		return repo, store, err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "gh-hud", Version: version}, &mcp.ServerOptions{Instructions: mcpInstructions})
	// The snapshot the agent last read a digest of, which is what its
	// briefing is written from. The dashboard may collect again before the
	// agent saves, and the briefing knows nothing of what that brought.
	var read digested[Snapshot]

	mcp.AddTool(server, &mcp.Tool{
		Name: "hud_digest",
		// The digest runs to well over a hundred thousand characters. Claude
		// Code saves a tool result past its default limit to a file instead of
		// showing it, and the agent the dashboard runs has no tool to read
		// files with, so the tool asks for the room it needs.
		Meta:        mcp.Meta{"anthropic/maxResultSizeChars": maxDigestChars},
		Description: "Read the current state of the repository for the signed-in GitHub user: their open pull requests, reviews waiting on them, others changing files they last edited, notifications about them, CI, releases, and each person's pull requests, the viewer's included: everything merged in the last 30 days and everything open. Call this before hud_save_briefing.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in digestInput) (*mcp.CallToolResult, Digest, error) {
		repo, store, err := open(ctx)
		if err != nil {
			return nil, Digest{}, err
		}
		snapshot, _ := store.viewersSnapshot(ctx)
		stale := snapshot == nil
		if snapshot != nil {
			at, err := time.Parse(time.RFC3339, snapshot.GeneratedAt)
			stale = err != nil || time.Since(at) > 15*time.Minute
		}
		if stale || in.Refresh {
			// The first copy of the history is made under the server's context,
			// not this call's, so a call given up on does not cut it off.
			if snapshot, err = syncNow(ctx, repo, store, untilMade(process), func(string) {}); err != nil {
				return nil, Digest{}, err
			}
		}
		read.set(snapshot)
		return nil, buildDigest(snapshot, store.read("state.json", "{}")), nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_save_briefing",
		Description: "Save the briefing the dashboard shows beside its computed facts. It replaces the previous briefing. Lines over their limit, and ids or logins that are not in the digest, are refused with the list of what to fix.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in briefingInput) (*mcp.CallToolResult, briefingSaved, error) {
		_, store, err := open(ctx)
		if err != nil {
			return nil, briefingSaved{}, err
		}
		snapshot, _ := store.viewersSnapshot(ctx)
		if snapshot == nil {
			return nil, briefingSaved{}, fmt.Errorf("no snapshot yet: call hud_digest first")
		}
		if problems := checkBriefing(in, snapshot); len(problems) > 0 {
			return nil, briefingSaved{}, fmt.Errorf("briefing not saved:\n- %s", strings.Join(problems, "\n- "))
		}
		stored := storedBriefing{
			WrittenAt: time.Now().UTC().Format(time.RFC3339), WrittenBy: in.Author, Snapshot: snapshot.GeneratedAt, Viewer: snapshot.Viewer.Login,
			Headline: in.Headline, Points: in.Points, Pulse: in.Pulse, Items: in.Items, People: in.People, Streams: in.Streams, Summary: in.Summary,
			CI: in.CI, Release: in.Release, Inbox: in.Inbox,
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
		if stored.People == nil {
			stored.People = map[string]string{}
		}
		if stored.Streams == nil {
			stored.Streams = map[string][]briefingStream{}
		}
		if stored.Summary == nil {
			stored.Summary = map[string]string{}
		}
		raw, err := json.MarshalIndent(stored, "", "  ")
		if err != nil {
			return nil, briefingSaved{}, err
		}
		if err := store.write("briefing.json", raw); err != nil {
			return nil, briefingSaved{}, err
		}
		// What it was written from, for telling later how much has changed.
		from := read.get()
		if from == nil || from.Repo != snapshot.Repo || from.Viewer.Login != snapshot.Viewer.Login {
			from = snapshot
		}
		now := briefingFacts(store, from)
		// The briefing is saved either way. Without its facts the dashboard
		// takes it to be current when it next looks (see movedBy).
		if err := saveBriefed(store, briefedFile, stored.WrittenAt, stored.Viewer, now); err != nil {
			fmt.Fprintln(os.Stderr, "gh hud: cannot save what the briefing was written from:", err)
		}
		return nil, briefingSaved{Saved: true, Snapshot: snapshot.GeneratedAt, Path: store.path("briefing.json")}, nil
	})

	return server.Run(process, &mcp.StdioTransport{})
}
