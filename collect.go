package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	mergedWindowDays = 30
	maxWorkflows     = 12
	ciPages          = 5
	runsPerWorkflow  = 40
)

func itoa(n int) string { return strconv.Itoa(n) }

type Snapshot struct {
	// GeneratedAt is when the collection began. A collection is saved each
	// time a part of it lands, and Revision counts those saves, starting at 1.
	// Until a part lands it is shown as the collection before had it.
	GeneratedAt string            `json:"generatedAt"`
	Revision    int               `json:"revision"`
	Repo        string            `json:"repo"`
	Viewer      Viewer            `json:"viewer"`
	Branches    Branches          `json:"branches"`
	Ownership   bool              `json:"ownership"`
	People      map[string]Person `json:"people"`
	OpenPRs     []PR              `json:"openPRs"`
	MergedPRs   []PR              `json:"mergedPRs"`
	// MergedAsOf is when the merged pull requests were last brought up to date.
	MergedAsOf string     `json:"mergedAsOf,omitempty"`
	CI         []Workflow `json:"ci"`
	// CIAsOf is when CI was last brought up to date, and CIReadAt when every
	// run in it was last read from GitHub: collections since then only asked
	// for the new and the unfinished ones.
	CIAsOf        string         `json:"ciAsOf,omitempty"`
	CIReadAt      string         `json:"ciReadAt,omitempty"`
	Notifications []Notification `json:"notifications"`
	Releases      []Release      `json:"releases"`
	ReleasePRs    []ReleasePR    `json:"releasePRs"`
	// Commits on the default branch that the release branch does not have yet.
	// The key keeps the prototype's name so one page reads both.
	AheadOfRelease *int `json:"developAheadOfMain"`
	// Alerts are the open Dependabot alerts for the manifests in AlertsFor,
	// the ones the viewer asked to watch. AlertsFor is empty when they asked
	// for none or may not read the repository's alerts.
	Alerts    []Alert  `json:"alerts"`
	AlertsFor []string `json:"alertsFor,omitempty"`
	// Issues are the tracker's issues that bear on this repository: work
	// assigned to someone that is in progress or to do, and the issue behind
	// each open or recently merged pull request. Tracker says where they came
	// from, and is nil when no tracker is set up.
	Issues  []Issue  `json:"issues"`
	Tracker *Tracker `json:"tracker,omitempty"`
	// OwnershipKey stands for the addresses "files you last edited" was
	// computed for (see addressesKey), not the addresses themselves. It is
	// empty when there was no history to compute it from. Merged pull requests
	// are carried over only for the same addresses.
	OwnershipKey string `json:"ownershipKey,omitempty"`
}

type Alert struct {
	Number    int    `json:"number"`
	Package   string `json:"package"`
	Manifest  string `json:"manifest"`
	Severity  string `json:"severity"`
	Summary   string `json:"summary"`
	URL       string `json:"url"`
	CreatedAt string `json:"createdAt"`
	// Scope is "runtime" or "development", and Transitive says the package
	// came in through another one rather than being asked for by name.
	Scope      string `json:"scope"`
	Transitive bool   `json:"transitive"`
	// FixedIn is the first version without the vulnerability, when there is one.
	FixedIn string `json:"fixedIn,omitempty"`
	// Fix is what Dependabot did about the alert. It is nil when GitHub was
	// not asked or did not say, and empty when Dependabot has opened no pull
	// request and reported no reason.
	Fix *AlertFix `json:"fix,omitempty"`
}

// AlertFix is Dependabot's attempt at an alert: the pull request it opened,
// or why it could not open one.
type AlertFix struct {
	Number int    `json:"number,omitempty"`
	URL    string `json:"url,omitempty"`
	State  string `json:"state,omitempty"`
	Draft  bool   `json:"draft,omitempty"`
	// Error is Dependabot's one-line reason and Detail the start of its explanation.
	Error  string `json:"error,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type Viewer struct {
	Login string `json:"login"`
	Name  string `json:"name"`
}

// Branches names where work lands (Default) and, for repositories that
// release by merging into a second long-lived branch, that branch (Release).
type Branches struct {
	Default string `json:"default"`
	Release string `json:"release"`
}

type Person struct {
	Name string `json:"name"`
	Bot  bool   `json:"bot"`
	// Avatar is the address of the profile picture GitHub serves for this login.
	Avatar string `json:"avatar,omitempty"`
	// ID is GitHub's number for the account, which is only asked for when a
	// tracker is set up (see fillIDs): a tracker that knows it too says who
	// its user is on GitHub.
	ID int64 `json:"id,omitempty"`
}

type Review struct {
	Login string `json:"login"`
	State string `json:"state"`
	At    string `json:"at"`
}

type FailedCheck struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type Checks struct {
	State   *string       `json:"state"`
	Total   int           `json:"total"`
	Failed  []FailedCheck `json:"failed"`
	Pending int           `json:"pending"`
}

type PR struct {
	Number            int      `json:"number"`
	Title             string   `json:"title"`
	URL               string   `json:"url"`
	Author            string   `json:"author"`
	IsDraft           bool     `json:"isDraft"`
	CreatedAt         string   `json:"createdAt"`
	UpdatedAt         string   `json:"updatedAt"`
	Base              string   `json:"base"`
	Head              string   `json:"head"`
	Additions         int      `json:"additions"`
	Deletions         int      `json:"deletions"`
	ChangedFiles      int      `json:"changedFiles"`
	ReviewDecision    *string  `json:"reviewDecision"`
	Mergeable         string   `json:"mergeable"`
	Labels            []string `json:"labels"`
	Requested         []string `json:"requested"`
	LatestReviews     []Review `json:"latestReviews"`
	Reviews           []Review `json:"reviews"`
	UnresolvedThreads int      `json:"unresolvedThreads"`
	Comments          int      `json:"comments"`
	Areas             []string `json:"areas"`
	TouchesMine       []Touch  `json:"touchesMine"`
	Linear            []string `json:"linear"`
	MergedAt          string   `json:"mergedAt,omitempty"`
	MergedBy          string   `json:"mergedBy,omitempty"`
	LastCommitAt      string   `json:"lastCommitAt,omitempty"`
	HeadSHA           string   `json:"headSha,omitempty"`
	Checks            *Checks  `json:"checks,omitempty"`
	// Description is the start of an open pull request's body as plain prose,
	// for the agent to summarize. Merged pull requests do not carry it.
	Description string `json:"description,omitempty"`
	// CanClose says GitHub lets the viewer close it: it is theirs, or they
	// may triage the repository. Only open pull requests are asked.
	CanClose bool `json:"canClose,omitempty"`
}

type Run struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
	CreatedAt  string `json:"createdAt"`
	Branch     string `json:"branch"`
	Event      string `json:"event"`
	URL        string `json:"url"`
	Title      string `json:"title"`
	Seconds    int    `json:"seconds"`
}

type Workflow struct {
	Name string `json:"name"`
	Runs []Run  `json:"runs"`
}

type Notification struct {
	ID        string `json:"id"`
	Reason    string `json:"reason"`
	Unread    bool   `json:"unread"`
	UpdatedAt string `json:"updatedAt"`
	Title     string `json:"title"`
	Type      string `json:"type"`
	Number    *int   `json:"number"`
	// State is open, draft, merged or closed for a pull request and open or
	// closed for an issue. It is empty when GitHub could not be asked.
	State string `json:"state,omitempty"`
	// Referrer goes in a link's notification_referrer_id so GitHub opens the
	// page as this notification, with its bar for Done and Unsubscribe.
	Referrer string `json:"referrer"`
}

type Release struct {
	Tag         string `json:"tag"`
	Name        string `json:"name"`
	PublishedAt string `json:"publishedAt"`
	URL         string `json:"url"`
	Author      string `json:"author"`
	Body        string `json:"body"`
}

type ReleasePR struct {
	Number    int     `json:"number"`
	Title     string  `json:"title"`
	State     string  `json:"state"`
	CreatedAt string  `json:"createdAt"`
	MergedAt  *string `json:"mergedAt"`
	URL       string  `json:"url"`
	Head      string  `json:"head"`
	Author    string  `json:"author"`
}

const prFields = `
number title url isDraft createdAt updatedAt baseRefName headRefName
additions deletions changedFiles reviewDecision mergeable
author { __typename login avatarUrl(size: 64) ... on User { name } }
labels(first: 10) { nodes { name } }
reviewRequests(first: 25) { nodes { requestedReviewer { __typename ... on User { login } ... on Team { name } ... on Bot { login } } } }
latestReviews(first: 15) { nodes { author { __typename login avatarUrl(size: 64) } state submittedAt } }
reviews(first: 40) { nodes { author { __typename login avatarUrl(size: 64) } state submittedAt } }
reviewThreads(first: 60) { nodes { isResolved } }
comments { totalCount }
files(first: 100) { nodes { path } }
`

// openNumbersQuery lists the open pull requests, most recently updated first.
// It asks for nothing else, so a page of a hundred comes back in under a second.
const openNumbersQuery = `
query($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    pullRequests(states: OPEN, first: 100, after: $cursor, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage endCursor }
      nodes { number }
    }
  }
}`

const openFields = prFields + `
state body viewerCanClose
commits(last: 1) { nodes { commit { oid committedDate statusCheckRollup { state contexts(first: 60) { nodes {
  __typename
  ... on CheckRun { name conclusion status detailsUrl startedAt checkSuite { workflowRun { event workflow { name } } } }
  ... on StatusContext { context state targetUrl createdAt }
} } } } } }
`

// detailsQuery asks for a handful of pull requests by number in one request,
// each under the alias p<number>.
func detailsQuery(numbers []int, fields string) string {
	var query strings.Builder
	query.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	for _, number := range numbers {
		fmt.Fprintf(&query, " p%d: pullRequest(number: %d) { ...pr }", number, number)
	}
	query.WriteString(" } } fragment pr on PullRequest {" + fields + "}")
	return query.String()
}

// mergedNumbersQuery lists merged pull requests by number alone. Asking the
// search for their details as well took five seconds or more for a page of
// twenty-five, one page after another.
const mergedNumbersQuery = `
query($q: String!, $cursor: String) {
  search(query: $q, type: ISSUE, first: 100, after: $cursor) {
    pageInfo { hasNextPage endCursor }
    nodes { ... on PullRequest { number } }
  }
}`

const mergedFields = prFields + ` mergedAt mergedBy { login } `

type gqlActor struct {
	Typename string `json:"__typename"`
	Login    string `json:"login"`
	Name     string `json:"name"`
	Avatar   string `json:"avatarUrl"`
}

type gqlReview struct {
	Author      *gqlActor `json:"author"`
	State       string    `json:"state"`
	SubmittedAt string    `json:"submittedAt"`
}

type gqlCheck struct {
	Typename   string `json:"__typename"`
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	Status     string `json:"status"`
	DetailsURL string `json:"detailsUrl"`
	Context    string `json:"context"`
	State      string `json:"state"`
	TargetURL  string `json:"targetUrl"`
	StartedAt  string `json:"startedAt"`
	CreatedAt  string `json:"createdAt"`
	CheckSuite *struct {
		WorkflowRun *struct {
			Event    string `json:"event"`
			Workflow struct {
				Name string `json:"name"`
			} `json:"workflow"`
		} `json:"workflowRun"`
	} `json:"checkSuite"`
}

// identity is what makes two entries the same check run twice: the job name
// alone is not enough, because several workflows have a job called "test".
func (c gqlCheck) identity() string {
	if c.Typename != "CheckRun" {
		return "status\x00" + c.Context
	}
	if c.CheckSuite != nil && c.CheckSuite.WorkflowRun != nil {
		run := c.CheckSuite.WorkflowRun
		return run.Workflow.Name + "\x00" + run.Event + "\x00" + c.Name
	}
	return "check\x00" + c.Name
}

func (c gqlCheck) at() string {
	if c.StartedAt != "" {
		return c.StartedAt
	}
	return c.CreatedAt
}

// latestChecks keeps the newest run of each check. A commit keeps every run
// it ever had, so a check that failed and then passed on a re-run is listed
// twice; GitHub's own page shows only the newest, and so should this one.
func latestChecks(all []gqlCheck) []gqlCheck {
	newest := map[string]int{}
	kept := []gqlCheck{}
	for _, check := range all {
		key := check.identity()
		index, seen := newest[key]
		if !seen {
			newest[key] = len(kept)
			kept = append(kept, check)
		} else if check.at() > kept[index].at() {
			kept[index] = check
		}
	}
	return kept
}

type gqlPR struct {
	Number         int       `json:"number"`
	Title          string    `json:"title"`
	URL            string    `json:"url"`
	IsDraft        bool      `json:"isDraft"`
	CreatedAt      string    `json:"createdAt"`
	UpdatedAt      string    `json:"updatedAt"`
	BaseRefName    string    `json:"baseRefName"`
	HeadRefName    string    `json:"headRefName"`
	Additions      int       `json:"additions"`
	Deletions      int       `json:"deletions"`
	ChangedFiles   int       `json:"changedFiles"`
	ReviewDecision *string   `json:"reviewDecision"`
	Mergeable      string    `json:"mergeable"`
	ViewerCanClose bool      `json:"viewerCanClose"`
	Author         *gqlActor `json:"author"`
	Body           string    `json:"body"`
	Labels         struct {
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
	} `json:"labels"`
	ReviewRequests struct {
		Nodes []struct {
			RequestedReviewer *gqlActor `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	LatestReviews struct {
		Nodes []gqlReview `json:"nodes"`
	} `json:"latestReviews"`
	Reviews struct {
		Nodes []gqlReview `json:"nodes"`
	} `json:"reviews"`
	ReviewThreads struct {
		Nodes []struct {
			IsResolved bool `json:"isResolved"`
		} `json:"nodes"`
	} `json:"reviewThreads"`
	Comments struct {
		TotalCount int `json:"totalCount"`
	} `json:"comments"`
	Files struct {
		Nodes []struct {
			Path string `json:"path"`
		} `json:"nodes"`
	} `json:"files"`
	// State is only asked for with the open pull requests.
	State    string    `json:"state"`
	MergedAt *string   `json:"mergedAt"`
	MergedBy *gqlActor `json:"mergedBy"`
	Commits  struct {
		Nodes []struct {
			Commit struct {
				OID               string `json:"oid"`
				CommittedDate     string `json:"committedDate"`
				StatusCheckRollup *struct {
					State    string `json:"state"`
					Contexts struct {
						Nodes []gqlCheck `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

type gqlPage struct {
	PageInfo struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []gqlPR `json:"nodes"`
}

// collector gathers one snapshot. People are discovered while shaping pull
// requests from two concurrent fetches, hence the lock.
type collector struct {
	repo     Repo
	viewerID int64
	// history waits for the repository's history the first time it is asked.
	history  func() fileHistory
	progress func(string)
	// slots bounds the requests for pull request details in flight.
	slots chan struct{}

	mu     sync.Mutex
	people map[string]Person
}

func (c *collector) note(actor gqlActor) {
	if actor.Login == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	known, ok := c.people[actor.Login]
	// A review only carries the login; keep a real name once any source has one.
	if !ok || (known.Name == actor.Login && actor.Name != "") {
		name := actor.Name
		if name == "" {
			name = actor.Login
		}
		known = Person{Name: name, Bot: actor.Typename == "Bot", Avatar: known.Avatar, ID: known.ID}
	}
	// People carried over from an earlier snapshot may have no picture yet.
	if actor.Avatar != "" {
		known.Avatar = actor.Avatar
	}
	c.people[actor.Login] = known
}

var plainLogin = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

// fillIDs asks GitHub for the account number of each person it is not known
// for yet, in one request. A number is kept with the person from one
// snapshot to the next, so after the first time this asks only about
// newcomers, and mostly asks nothing. Someone GitHub no longer has stays
// without one.
func (c *collector) fillIDs(ctx context.Context) {
	c.mu.Lock()
	var logins []string
	for login, person := range c.people {
		if !person.Bot && person.ID == 0 && plainLogin.MatchString(login) {
			logins = append(logins, login)
		}
	}
	c.mu.Unlock()
	if len(logins) == 0 {
		return
	}
	sort.Strings(logins)
	var query strings.Builder
	query.WriteString("query {")
	for index, login := range logins {
		fmt.Fprintf(&query, " u%d: user(login: %q) { databaseId }", index, login)
	}
	query.WriteString(" }")
	var found map[string]*struct {
		DatabaseID int64 `json:"databaseId"`
	}
	if _, err := graphqlPartial(ctx, query.String(), nil, &found); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for index, login := range logins {
		if user := found["u"+itoa(index)]; user != nil && user.DatabaseID != 0 {
			person := c.people[login]
			person.ID = user.DatabaseID
			c.people[login] = person
		}
	}
}

// Two digits or more, so a dependency branch such as `ws-8.23.1` is not read as an issue key.
var trackerKey = regexp.MustCompile(`\b[A-Z]{2,6}-\d{2,6}\b`)

// A cancelled run is not a failure: it usually means a newer push replaced it.
var failedConclusions = map[string]bool{
	"FAILURE": true, "TIMED_OUT": true, "STARTUP_FAILURE": true, "ACTION_REQUIRED": true,
}

// areaOf groups a path by its top-level folder, which is how most
// repositories divide ownership. Files at the root share one bucket.
func areaOf(path string) string {
	top, _, nested := strings.Cut(path, "/")
	if !nested {
		return "root"
	}
	return top
}

func topAreas(paths []string) []string {
	counts := map[string]int{}
	for _, path := range paths {
		counts[areaOf(path)]++
	}
	areas := make([]string, 0, len(counts))
	for area := range counts {
		areas = append(areas, area)
	}
	sort.Slice(areas, func(a, b int) bool {
		if counts[areas[a]] != counts[areas[b]] {
			return counts[areas[a]] > counts[areas[b]]
		}
		return areas[a] < areas[b]
	})
	if len(areas) > 4 {
		areas = areas[:4]
	}
	return areas
}

func shapeReviews(nodes []gqlReview, skipLogin string) []Review {
	reviews := []Review{}
	for _, node := range nodes {
		if node.Author == nil || node.Author.Login == skipLogin {
			continue
		}
		reviews = append(reviews, Review{Login: node.Author.Login, State: node.State, At: node.SubmittedAt})
	}
	return reviews
}

func (c *collector) shapePR(node gqlPR) PR {
	author := gqlActor{Typename: "User", Login: "ghost"}
	if node.Author != nil {
		author = *node.Author
	}
	c.note(author)
	for _, review := range node.Reviews.Nodes {
		if review.Author != nil {
			c.note(*review.Author)
		}
	}

	paths := make([]string, 0, len(node.Files.Nodes))
	for _, file := range node.Files.Nodes {
		paths = append(paths, file.Path)
	}
	labels := []string{}
	for _, label := range node.Labels.Nodes {
		labels = append(labels, label.Name)
	}
	requested := []string{}
	for _, request := range node.ReviewRequests.Nodes {
		reviewer := request.RequestedReviewer
		switch {
		case reviewer == nil:
		case reviewer.Login != "":
			requested = append(requested, reviewer.Login)
		default:
			requested = append(requested, "team:"+reviewer.Name)
		}
	}
	unresolved := 0
	for _, thread := range node.ReviewThreads.Nodes {
		if !thread.IsResolved {
			unresolved++
		}
	}
	keys := trackerKey.FindAllString(strings.ToUpper(node.Title+" "+node.HeadRefName), -1)
	sort.Strings(keys)
	keys = dedupe(keys)

	pr := PR{
		Number:            node.Number,
		Title:             node.Title,
		URL:               node.URL,
		Author:            author.Login,
		IsDraft:           node.IsDraft,
		CreatedAt:         node.CreatedAt,
		UpdatedAt:         node.UpdatedAt,
		Base:              node.BaseRefName,
		Head:              node.HeadRefName,
		Additions:         node.Additions,
		Deletions:         node.Deletions,
		ChangedFiles:      node.ChangedFiles,
		ReviewDecision:    node.ReviewDecision,
		Mergeable:         node.Mergeable,
		Labels:            labels,
		Requested:         requested,
		LatestReviews:     shapeReviews(node.LatestReviews.Nodes, ""),
		Reviews:           shapeReviews(node.Reviews.Nodes, author.Login),
		UnresolvedThreads: unresolved,
		Comments:          node.Comments.TotalCount,
		Areas:             topAreas(paths),
		TouchesMine:       touchesMine(paths, author.Name, node.CreatedAt, c.history()),
		Linear:            keys,
		Description:       describe(node.Body),
		CanClose:          node.ViewerCanClose,
	}
	if node.MergedAt != nil {
		pr.MergedAt = *node.MergedAt
		if node.MergedBy != nil {
			pr.MergedBy = node.MergedBy.Login
		}
	}
	if len(node.Commits.Nodes) > 0 {
		commit := node.Commits.Nodes[0].Commit
		pr.LastCommitAt, pr.HeadSHA = commit.CommittedDate, commit.OID
		checks := &Checks{Failed: []FailedCheck{}}
		if rollup := commit.StatusCheckRollup; rollup != nil {
			for _, check := range latestChecks(rollup.Contexts.Nodes) {
				checks.Total++
				if check.Typename == "CheckRun" {
					if check.Status != "COMPLETED" {
						checks.Pending++
					} else if failedConclusions[check.Conclusion] {
						checks.Failed = append(checks.Failed, FailedCheck{Name: check.Name, URL: check.DetailsURL})
					}
				} else if check.State == "PENDING" {
					checks.Pending++
				} else if check.State == "FAILURE" || check.State == "ERROR" {
					checks.Failed = append(checks.Failed, FailedCheck{Name: check.Context, URL: check.TargetURL})
				}
			}
			// GitHub's own rollup state counts superseded and cancelled runs,
			// so the state is worked out from the runs that still stand.
			state := "SUCCESS"
			if len(checks.Failed) > 0 {
				state = "FAILURE"
			} else if checks.Pending > 0 {
				state = "PENDING"
			}
			checks.State = &state
		}
		pr.Checks = checks
	}
	return pr
}

func dedupe(sorted []string) []string {
	out := []string{}
	for index, value := range sorted {
		if index == 0 || value != sorted[index-1] {
			out = append(out, value)
		}
	}
	return out
}

// The details of a pull request are slow to ask for: a request for ten takes
// two to three seconds, and one for five is no slower than one for two. So
// they are asked for five at a time, up to thirty requests at once. A hundred
// pull requests then take about two seconds, half what ten at a time, eight
// requests at once, took.
const (
	detailBatch    = 5
	detailRequests = 30
)

// inBatches asks for count things detailBatch at a time, calling ask with
// each batch's bounds from several goroutines at once, and returns the first
// failure. The collector's slots are shared, so two calls running together
// stay within detailRequests.
func (c *collector) inBatches(count int, ask func(lo, hi int) error) error {
	var (
		wait     sync.WaitGroup
		mu       sync.Mutex
		firstErr error
	)
	for lo := 0; lo < count; lo += detailBatch {
		hi := min(lo+detailBatch, count)
		wait.Add(1)
		go func() {
			defer wait.Done()
			c.slots <- struct{}{}
			defer func() { <-c.slots }()
			if err := ask(lo, hi); err != nil {
				mu.Lock()
				if firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
			}
		}()
	}
	wait.Wait()
	return firstErr
}

// details asks for pull requests by number and hands each one found to `each`
// as its request returns, from several goroutines at once. A number GitHub no
// longer resolves is skipped rather than failing the collection.
func (c *collector) details(ctx context.Context, numbers []int, fields string, each func(gqlPR)) error {
	return c.inBatches(len(numbers), func(lo, hi int) error {
		batch := numbers[lo:hi]
		var data struct {
			Repository map[string]*gqlPR `json:"repository"`
		}
		vars := map[string]string{"owner": c.repo.Owner, "name": c.repo.Name}
		if _, err := graphqlPartial(ctx, detailsQuery(batch, fields), vars, &data); err != nil {
			return err
		}
		for _, number := range batch {
			if node := data.Repository[fmt.Sprintf("p%d", number)]; node != nil {
				each(*node)
			}
		}
		return nil
	})
}

// fetchOpen reads the open pull requests. `known` is the ones that were open
// at the last collection: nearly all of them still are, so their details are
// asked for straight away, while GitHub is still listing which are open now.
func (c *collector) fetchOpen(ctx context.Context, known []int) ([]PR, error) {
	var (
		mu    sync.Mutex
		found = map[int]PR{}
		total = len(known)
	)
	keep := func(node gqlPR) {
		// One merged or closed since it was listed is no longer open.
		if node.State != "OPEN" {
			return
		}
		pr := c.shapePR(node)
		mu.Lock()
		defer mu.Unlock()
		found[pr.Number] = pr
		c.progress(fmt.Sprintf("open pull requests: %d of %d", len(found), total))
	}
	early := make(chan error, 1)
	go func() { early <- c.details(ctx, known, openFields, keep) }()

	asked := map[int]bool{}
	for _, number := range known {
		asked[number] = true
	}
	numbers := []int{}
	cursor := ""
	for {
		var data struct {
			Repository struct {
				PullRequests gqlPage `json:"pullRequests"`
			} `json:"repository"`
		}
		vars := map[string]string{"owner": c.repo.Owner, "name": c.repo.Name, "cursor": cursor}
		if err := graphql(ctx, openNumbersQuery, vars, &data); err != nil {
			<-early
			return nil, err
		}
		page := data.Repository.PullRequests
		for _, node := range page.Nodes {
			numbers = append(numbers, node.Number)
		}
		if !page.PageInfo.HasNextPage {
			break
		}
		cursor = page.PageInfo.EndCursor
	}
	added := []int{}
	for _, number := range numbers {
		if !asked[number] {
			added = append(added, number)
		}
	}
	mu.Lock()
	total = len(numbers)
	mu.Unlock()
	err := c.details(ctx, added, openFields, keep)
	if earlyErr := <-early; earlyErr != nil {
		err = earlyErr
	}
	if err != nil {
		return nil, err
	}
	// The list is in GitHub's order, most recently updated first, and says
	// which are open: one that was known and is not listed has closed.
	prs := []PR{}
	for _, number := range numbers {
		if pr, ok := found[number]; ok {
			prs = append(prs, pr)
		}
	}
	return prs, nil
}

// fetchMerged asks only for pull requests merged since `since` that are not
// in `have`. A merged pull request never changes again in ways this page
// shows, so the ones the previous snapshot has are carried over by the caller.
func (c *collector) fetchMerged(ctx context.Context, since time.Time, have map[int]bool) ([]PR, error) {
	numbers := []int{}
	cursor := ""
	query := fmt.Sprintf("repo:%s is:pr is:merged merged:>=%s sort:updated-desc", c.repo.Slug(), since.UTC().Format("2006-01-02"))
	for {
		var data struct {
			Search gqlPage `json:"search"`
		}
		if err := graphql(ctx, mergedNumbersQuery, map[string]string{"q": query, "cursor": cursor}, &data); err != nil {
			return nil, err
		}
		for _, node := range data.Search.Nodes {
			if node.Number != 0 && !have[node.Number] {
				numbers = append(numbers, node.Number)
			}
		}
		if !data.Search.PageInfo.HasNextPage {
			break
		}
		cursor = data.Search.PageInfo.EndCursor
	}
	var mu sync.Mutex
	prs := []PR{}
	err := c.details(ctx, numbers, mergedFields, func(node gqlPR) {
		if node.MergedAt == nil {
			return
		}
		pr := c.shapePR(node)
		mu.Lock()
		defer mu.Unlock()
		prs = append(prs, pr)
		c.progress(fmt.Sprintf("merged pull requests: %d of %d", len(prs), len(numbers)))
	})
	return prs, err
}

// Workflows that only ever run on a timer or by hand are housekeeping, and
// would bury the ones that say something about the health of the code.
var codeEvents = map[string]bool{"push": true, "pull_request": true, "pull_request_target": true, "merge_group": true}

// ciRun is a workflow run as the REST API gives it.
type ciRun struct {
	WorkflowName string `json:"name"`
	DatabaseID   int64  `json:"id"`
	Conclusion   string `json:"conclusion"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	Event        string `json:"event"`
	HeadBranch   string `json:"head_branch"`
	URL          string `json:"html_url"`
	DisplayTitle string `json:"display_title"`
}

func shapeRun(item ciRun) Run {
	conclusion := item.Conclusion
	if conclusion == "" {
		conclusion = item.Status
	}
	return Run{
		ID: item.DatabaseID, Conclusion: conclusion, CreatedAt: item.CreatedAt, Branch: item.HeadBranch,
		Event: item.Event, URL: item.URL, Title: item.DisplayTitle, Seconds: secondsBetween(item.CreatedAt, item.UpdatedAt),
	}
}

// What a run that has not finished carries in place of a conclusion.
var unfinished = map[string]bool{"queued": true, "in_progress": true, "waiting": true, "requested": true, "pending": true}

// A finished run only changes when someone runs it again, so a collection
// asks for the runs that are new or were still going at the last one, and
// keeps the rest. Every run is read again this often, which is how long a
// re-run of an old one can go unnoticed.
const ciReadEvery = 30 * time.Minute

// newRuns adds to the last collection's workflows the runs created since its
// oldest unfinished one. It reports false when that cannot be done in one
// request, and every run should be read instead.
func (c *collector) newRuns(ctx context.Context, previous *Snapshot) ([]Workflow, bool) {
	since := previous.CIAsOf
	for _, workflow := range previous.CI {
		for _, run := range workflow.Runs {
			if unfinished[run.Conclusion] && run.CreatedAt < since {
				since = run.CreatedAt
			}
		}
	}
	from, err := time.Parse(time.RFC3339, since)
	if err != nil {
		return nil, false
	}
	// A run is listed a moment after it is created.
	from = from.Add(-time.Minute)
	var page struct {
		Total int     `json:"total_count"`
		Runs  []ciRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("repos/%s/actions/runs?per_page=100&exclude_pull_requests=true&created=%%3E%%3D%s",
		c.repo.Slug(), from.UTC().Format(time.RFC3339))
	if ghJSON(ctx, &page, "api", path) != nil || page.Total > len(page.Runs) {
		return nil, false
	}
	return mergeRuns(previous.CI, page.Runs), true
}

// mergeRuns puts fresh runs into the workflows already shown: a run that is
// there is replaced by what it is now, and a new one is added.
func mergeRuns(shown []Workflow, fresh []ciRun) []Workflow {
	byName := map[string]*Workflow{}
	workflows := []*Workflow{}
	for _, workflow := range shown {
		copied := Workflow{Name: workflow.Name, Runs: append([]Run{}, workflow.Runs...)}
		byName[workflow.Name] = &copied
		workflows = append(workflows, &copied)
	}
	// A workflow that is not shown yet joins once it runs on a code event.
	onCode := map[string]bool{}
	for _, item := range fresh {
		onCode[item.WorkflowName] = onCode[item.WorkflowName] || codeEvents[item.Event]
	}
	for _, item := range fresh {
		workflow, ok := byName[item.WorkflowName]
		if !ok {
			if !onCode[item.WorkflowName] {
				continue
			}
			workflow = &Workflow{Name: item.WorkflowName, Runs: []Run{}}
			byName[item.WorkflowName] = workflow
			workflows = append(workflows, workflow)
		}
		run := shapeRun(item)
		replaced := false
		for index := range workflow.Runs {
			if workflow.Runs[index].ID == run.ID {
				workflow.Runs[index], replaced = run, true
			}
		}
		if !replaced {
			workflow.Runs = append(workflow.Runs, run)
		}
	}
	merged := []Workflow{}
	for _, workflow := range workflows {
		sort.SliceStable(workflow.Runs, func(a, b int) bool { return workflow.Runs[a].CreatedAt > workflow.Runs[b].CreatedAt })
		if len(workflow.Runs) > runsPerWorkflow {
			workflow.Runs = workflow.Runs[:runsPerWorkflow]
		}
		merged = append(merged, *workflow)
	}
	return busiestWorkflows(merged)
}

// busiestWorkflows keeps the workflows with the most runs, in name order.
func busiestWorkflows(workflows []Workflow) []Workflow {
	sort.SliceStable(workflows, func(a, b int) bool { return len(workflows[a].Runs) > len(workflows[b].Runs) })
	if len(workflows) > maxWorkflows {
		workflows = workflows[:maxWorkflows]
	}
	sort.SliceStable(workflows, func(a, b int) bool { return workflows[a].Name < workflows[b].Name })
	return workflows
}

// allRuns reads the newest runs, a hundred to a page. `gh run list` reads the
// same pages one after another, which takes over ten seconds, so they are
// asked for side by side here.
func (c *collector) allRuns(ctx context.Context) ([]Workflow, error) {
	pages := make([][]ciRun, ciPages)
	errs := make([]error, ciPages)
	var wait sync.WaitGroup
	for index := range pages {
		wait.Add(1)
		go func() {
			defer wait.Done()
			var page struct {
				Runs []ciRun `json:"workflow_runs"`
			}
			// Each run otherwise lists its pull requests, which nothing here reads.
			path := fmt.Sprintf("repos/%s/actions/runs?per_page=100&exclude_pull_requests=true&page=%d", c.repo.Slug(), index+1)
			errs[index] = ghJSON(ctx, &page, "api", path)
			pages[index] = page.Runs
		}()
	}
	wait.Wait()
	raw := []ciRun{}
	// A run that starts between two requests moves the rest down a place, and
	// the one at a page's edge is then returned twice.
	seen := map[int64]bool{}
	for index, page := range pages {
		if errs[index] != nil {
			return nil, errs[index]
		}
		for _, run := range page {
			if !seen[run.DatabaseID] {
				seen[run.DatabaseID] = true
				raw = append(raw, run)
			}
		}
	}
	byName := map[string]*Workflow{}
	onCode := map[string]bool{}
	order := []string{}
	for _, item := range raw {
		workflow, ok := byName[item.WorkflowName]
		if !ok {
			workflow = &Workflow{Name: item.WorkflowName, Runs: []Run{}}
			byName[item.WorkflowName] = workflow
			order = append(order, item.WorkflowName)
		}
		if codeEvents[item.Event] {
			onCode[item.WorkflowName] = true
		}
		if len(workflow.Runs) < runsPerWorkflow {
			workflow.Runs = append(workflow.Runs, shapeRun(item))
		}
	}
	workflows := []Workflow{}
	for _, name := range order {
		if onCode[name] {
			workflows = append(workflows, *byName[name])
		}
	}
	return busiestWorkflows(workflows), nil
}

func secondsBetween(from, to string) int {
	start, errA := time.Parse(time.RFC3339, from)
	end, errB := time.Parse(time.RFC3339, to)
	if errA != nil || errB != nil {
		return 0
	}
	return int(end.Sub(start).Seconds())
}

// fetchAlerts lists the open Dependabot alerts for the given manifests,
// newest first. One page holds a hundred, which is more than anyone watching
// a few manifests should have open.
func (c *collector) fetchAlerts(ctx context.Context, manifests []string) ([]Alert, error) {
	var raw []struct {
		Number     int    `json:"number"`
		URL        string `json:"html_url"`
		CreatedAt  string `json:"created_at"`
		Dependency struct {
			Package struct {
				Name string `json:"name"`
			} `json:"package"`
			Manifest     string `json:"manifest_path"`
			Scope        string `json:"scope"`
			Relationship string `json:"relationship"`
		} `json:"dependency"`
		Advisory struct {
			Severity string `json:"severity"`
			Summary  string `json:"summary"`
		} `json:"security_advisory"`
		Vulnerability struct {
			FirstPatched *struct {
				Identifier string `json:"identifier"`
			} `json:"first_patched_version"`
		} `json:"security_vulnerability"`
	}
	query := url.Values{"state": {"open"}, "per_page": {"100"}, "manifest": {strings.Join(manifests, ",")}}
	if err := ghJSON(ctx, &raw, "api", "repos/"+c.repo.Slug()+"/dependabot/alerts?"+query.Encode()); err != nil {
		return nil, err
	}
	alerts := []Alert{}
	for _, item := range raw {
		alert := Alert{Number: item.Number, Package: item.Dependency.Package.Name, Manifest: item.Dependency.Manifest,
			Severity: item.Advisory.Severity, Summary: item.Advisory.Summary, URL: item.URL, CreatedAt: item.CreatedAt,
			Scope: item.Dependency.Scope, Transitive: item.Dependency.Relationship == "transitive"}
		if item.Vulnerability.FirstPatched != nil {
			alert.FixedIn = item.Vulnerability.FirstPatched.Identifier
		}
		alerts = append(alerts, alert)
	}
	if len(alerts) > 0 {
		fixes := c.fetchFixes(ctx)
		for index := range alerts {
			if fix, ok := fixes[alerts[index].Number]; ok {
				alerts[index].Fix = &fix
			}
		}
	}
	return alerts, nil
}

const fixPages = 5

// fetchFixes reads, for the repository's open alerts, the pull request
// Dependabot opened or its reason for opening none. Only the GraphQL API
// says so, and it cannot filter by manifest, so this reads the open alerts
// of the whole repository, up to five hundred. What it cannot read is left
// out, and those alerts say nothing about a fix.
func (c *collector) fetchFixes(ctx context.Context) map[int]AlertFix {
	const query = `query($owner: String!, $name: String!, $cursor: String) {
  repository(owner: $owner, name: $name) {
    vulnerabilityAlerts(first: 100, states: OPEN, after: $cursor) {
      pageInfo { hasNextPage endCursor }
      nodes {
        number
        dependabotUpdate {
          pullRequest { number url state isDraft }
          error { title body }
        }
      }
    }
  }
}`
	fixes := map[int]AlertFix{}
	cursor := ""
	for page := 0; page < fixPages; page++ {
		var out struct {
			Repository struct {
				VulnerabilityAlerts struct {
					PageInfo struct {
						HasNextPage bool   `json:"hasNextPage"`
						EndCursor   string `json:"endCursor"`
					} `json:"pageInfo"`
					Nodes []struct {
						Number int `json:"number"`
						Update *struct {
							PullRequest *struct {
								Number  int    `json:"number"`
								URL     string `json:"url"`
								State   string `json:"state"`
								IsDraft bool   `json:"isDraft"`
							} `json:"pullRequest"`
							Error *struct {
								Title string `json:"title"`
								Body  string `json:"body"`
							} `json:"error"`
						} `json:"dependabotUpdate"`
					} `json:"nodes"`
				} `json:"vulnerabilityAlerts"`
			} `json:"repository"`
		}
		if err := graphql(ctx, query, map[string]string{"owner": c.repo.Owner, "name": c.repo.Name, "cursor": cursor}, &out); err != nil {
			break
		}
		for _, node := range out.Repository.VulnerabilityAlerts.Nodes {
			fix := AlertFix{}
			if update := node.Update; update != nil {
				if pr := update.PullRequest; pr != nil {
					fix.Number, fix.URL, fix.State, fix.Draft = pr.Number, pr.URL, strings.ToLower(pr.State), pr.IsDraft
				}
				if update.Error != nil {
					fix.Error, fix.Detail = update.Error.Title, clip(strings.ReplaceAll(update.Error.Body, "`", ""), 600)
				}
			}
			fixes[node.Number] = fix
		}
		if !out.Repository.VulnerabilityAlerts.PageInfo.HasNextPage {
			break
		}
		cursor = out.Repository.VulnerabilityAlerts.PageInfo.EndCursor
	}
	return fixes
}

// refused matches what gh reports when the viewer may not read something, or
// the repository does not have it switched on.
var refused = regexp.MustCompile(`HTTP 40[34]`)

var subjectNumber = regexp.MustCompile(`/(?:pulls|issues)/(\d+)$`)

// ghNotification is a thread in the viewer's inbox as GitHub's REST API has it.
type ghNotification struct {
	ID        string `json:"id"`
	Reason    string `json:"reason"`
	Unread    bool   `json:"unread"`
	UpdatedAt string `json:"updated_at"`
	Subject   struct {
		Title string `json:"title"`
		Type  string `json:"type"`
		URL   string `json:"url"`
	} `json:"subject"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

func (c *collector) shapeNotification(item ghNotification) Notification {
	shaped := Notification{ID: item.ID, Reason: item.Reason, Unread: item.Unread, UpdatedAt: item.UpdatedAt,
		Title: item.Subject.Title, Type: item.Subject.Type, Referrer: notificationReferrer(item.ID, c.viewerID)}
	if match := subjectNumber.FindStringSubmatch(item.Subject.URL); match != nil {
		number, _ := strconv.Atoi(match[1])
		shaped.Number = &number
	}
	return shaped
}

// fetchNotifications lists the viewer's GitHub inbox for the repository:
// the unread and the read threads. all=true alone also returns the threads
// marked done, reported as read with nothing that names them, so is_done=false
// asks GitHub to leave those out.
func (c *collector) fetchNotifications(ctx context.Context) ([]Notification, error) {
	var raw []ghNotification
	if err := ghJSON(ctx, &raw, "api", "repos/"+c.repo.Slug()+"/notifications?all=true&is_done=false&per_page=100"); err != nil {
		return nil, err
	}
	notifications := []Notification{}
	for _, item := range raw {
		notifications = append(notifications, c.shapeNotification(item))
	}
	c.fillStates(ctx, notifications)
	return notifications, nil
}

// errNoSnapshot is why the notifications cannot be refreshed alone: there is
// no snapshot of this account's to put them in.
var errNoSnapshot = errors.New("nothing has been collected for this account yet")

// refreshInbox puts the repository's notifications as GitHub has them now
// into the saved snapshot and leaves the rest of it as it was, its date
// included. The revision goes up, which is what tells an open page.
func refreshInbox(ctx context.Context, repo Repo, store *Store) error {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return err
	}
	snapshot := store.snapshot()
	if snapshot == nil || snapshot.Viewer.Login != viewer.Login {
		return errNoSnapshot
	}
	notifications, err := (&collector{repo: repo, viewerID: viewer.ID}).fetchNotifications(ctx)
	if err != nil {
		return err
	}
	snapshot.Notifications = notifications
	snapshot.Revision++
	return store.saveSnapshot(snapshot)
}

// notificationReferrer is the id GitHub's own inbox puts on its links: the
// node id of the viewer's notification thread. That is "NT_" and the
// unpadded URL-safe base64 of the MessagePack array [0, viewer id,
// "thread id:viewer id"]. GitHub does not document it or return it from the
// REST API, so it is built here the way GitHub builds it.
func notificationReferrer(threadID string, viewerID int64) string {
	packed := []byte{0x93, 0x00}
	switch {
	case viewerID < 1<<7:
		packed = append(packed, byte(viewerID))
	case viewerID < 1<<8:
		packed = append(packed, 0xcc, byte(viewerID))
	case viewerID < 1<<16:
		packed = binary.BigEndian.AppendUint16(append(packed, 0xcd), uint16(viewerID))
	case viewerID < 1<<32:
		packed = binary.BigEndian.AppendUint32(append(packed, 0xce), uint32(viewerID))
	default:
		packed = binary.BigEndian.AppendUint64(append(packed, 0xcf), uint64(viewerID))
	}
	key := threadID + ":" + strconv.FormatInt(viewerID, 10)
	if len(key) < 32 {
		packed = append(packed, 0xa0|byte(len(key)))
	} else {
		packed = append(packed, 0xd9, byte(len(key)))
	}
	return "NT_" + base64.RawURLEncoding.EncodeToString(append(packed, key...))
}

// fillStates asks what each notification's pull request or issue is now. The
// notification does not say, and one about a closed pull request matches
// nothing else that is collected. The dashboard draws a plain icon for a
// missing state, so a failure here is not worth failing the collection for.
func (c *collector) fillStates(ctx context.Context, notifications []Notification) {
	var query strings.Builder
	query.WriteString("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) {")
	asked := map[int]bool{}
	for _, n := range notifications {
		if n.Number == nil || asked[*n.Number] {
			continue
		}
		asked[*n.Number] = true
		fmt.Fprintf(&query, " n%d: issueOrPullRequest(number: %d) { ... on PullRequest { state isDraft } ... on Issue { state } }", *n.Number, *n.Number)
	}
	if len(asked) == 0 {
		return
	}
	query.WriteString(" } }")
	var data struct {
		Repository map[string]*struct {
			State   string `json:"state"`
			IsDraft bool   `json:"isDraft"`
		} `json:"repository"`
	}
	if err := graphql(ctx, query.String(), map[string]string{"owner": c.repo.Owner, "name": c.repo.Name}, &data); err != nil {
		return
	}
	for i := range notifications {
		n := &notifications[i]
		if n.Number == nil {
			continue
		}
		found := data.Repository[fmt.Sprintf("n%d", *n.Number)]
		if found == nil {
			continue
		}
		n.State = stateOf(found.State, found.IsDraft)
	}
}

// stateOf is a notification's state as the page names it: open, draft,
// merged or closed.
func stateOf(state string, draft bool) string {
	if state == "OPEN" && draft {
		return "draft"
	}
	return strings.ToLower(state)
}

type releaseInfo struct {
	releases []Release
	prs      []ReleasePR
	ahead    *int
}

func (c *collector) fetchReleases(ctx context.Context) (releaseInfo, error) {
	info := releaseInfo{releases: []Release{}, prs: []ReleasePR{}}
	var raw []struct {
		TagName     string `json:"tag_name"`
		Name        string `json:"name"`
		PublishedAt string `json:"published_at"`
		HTMLURL     string `json:"html_url"`
		Body        string `json:"body"`
		Author      *struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	if err := ghJSON(ctx, &raw, "api", "repos/"+c.repo.Slug()+"/releases?per_page=6"); err != nil {
		return info, err
	}
	for index, item := range raw {
		release := Release{Tag: item.TagName, Name: item.Name, PublishedAt: item.PublishedAt, URL: item.HTMLURL}
		if item.Author != nil {
			release.Author = item.Author.Login
		}
		// Release notes are long, and only the newest two are ever shown.
		if index < 2 {
			release.Body = truncate(item.Body, 6000)
		}
		info.releases = append(info.releases, release)
	}
	if c.repo.Branches.Release == "" {
		return info, nil
	}

	var prs []struct {
		Number      int     `json:"number"`
		Title       string  `json:"title"`
		State       string  `json:"state"`
		CreatedAt   string  `json:"createdAt"`
		MergedAt    *string `json:"mergedAt"`
		URL         string  `json:"url"`
		HeadRefName string  `json:"headRefName"`
		Author      struct {
			Login string `json:"login"`
		} `json:"author"`
	}
	err := ghJSON(ctx, &prs, "pr", "list", "--repo", c.repo.Slug(), "--base", c.repo.Branches.Release, "--state", "all",
		"--limit", "12", "--json", "number,title,state,createdAt,mergedAt,url,headRefName,author")
	if err != nil {
		return info, err
	}
	for _, pr := range prs {
		info.prs = append(info.prs, ReleasePR{Number: pr.Number, Title: pr.Title, State: pr.State, CreatedAt: pr.CreatedAt,
			MergedAt: pr.MergedAt, URL: pr.URL, Head: pr.HeadRefName, Author: pr.Author.Login})
	}
	var compare struct {
		AheadBy int `json:"ahead_by"`
	}
	path := fmt.Sprintf("repos/%s/compare/%s...%s", c.repo.Slug(), c.repo.Branches.Release, c.repo.Branches.Default)
	if err := ghJSON(ctx, &compare, "api", path); err == nil {
		info.ahead = &compare.AheadBy
	}
	return info, nil
}

// A description is read section by section. Authors put the problem first and
// the change after it, often past a long problem, so each section gets an equal
// share: a long problem cannot crowd the change out of what the agent reads.
const (
	maxDescription = 1200
	minSection     = 150
	// What blocks a merge gets a larger share than the other sections.
	blockingShare = 400
	maxToDo       = 120
)

var (
	htmlComment  = regexp.MustCompile(`(?s)<!--.*?-->`)
	htmlTag      = regexp.MustCompile(`<[^>]+>`)
	markdownLink = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	bareURL      = regexp.MustCompile(`https?://\S+`)
	// An unticked item is something still to do before the pull request can
	// merge, so it is kept; a ticked one is done and says nothing more.
	openBox = regexp.MustCompile(`^\s*[-*]\s*\[ \]\s+(.*)$`)
	doneBox = regexp.MustCompile(`^\s*[-*]\s*\[[xX]\]\s`)
	heading = regexp.MustCompile(`^\s*(#{1,6})\s+(.*)$`)
	// A line that opens in bold is a heading too, below every # heading, as
	// authors number the parts of a change that way. What follows the bold
	// stays as the section's first words.
	boldLine  = regexp.MustCompile(`^\s*\*\*([^*]+)\*\*:?(.*)$`)
	generated = regexp.MustCompile(`(?i)generated with \[?claude code|co-authored-by:`)
	listMark  = regexp.MustCompile(`^\s*([-*>]|\d+\.)\s+`)
	spaces    = regexp.MustCompile(`\s+`)
	// Sections about checking the change say nothing about what it is.
	checkingSection = regexp.MustCompile(`(?i)^(test|testing|tests|test plan|how to test|verification|verified|post-deploy|evidence|merge danger|screenshots?|checklist|qa|related|references|full results)\b`)
	// Sections that say what stops a merge or what someone must do by hand.
	// They come right after the opening, so trimming never cuts them.
	blockingSection = regexp.MustCompile(`(?i)^(before merg|merge order|merging|blockers?|blocked|do not merge|depends on|stack(ing| position)?|rollout|deploy(ment)?( (note|scope|order|steps?)|\s*/|$)|left pending|pending|not done|open questions?|open decisions?|manual steps?|caution|warning|draft until)|\b(open decision|do not merge|before merg|blocked)\b`)
)

// describe turns a pull request body into prose for the agent: template
// comments, code, tables, markup, links, ticked checklist items and the
// sections on how it was tested go, so what is left is what the author wrote
// about the change. What still blocks a merge leads: the opening, then the
// unticked items as "Still to do", then sections such as "Before merging",
// then the rest.
func describe(body string) string {
	body = htmlComment.ReplaceAllString(body, "\n")
	type section struct {
		name  string
		lines []string
	}
	sections := []section{{}}
	fenced, skipping, skipLevel := false, false, 0
	todo := []string{}
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fenced = !fenced
			continue
		}
		if fenced || strings.HasPrefix(trimmed, "|") || doneBox.MatchString(line) || generated.MatchString(line) {
			continue
		}
		if match := openBox.FindStringSubmatch(line); match != nil {
			if !skipping {
				// The first sentence names the item; the rest explains it.
				item, _, _ := strings.Cut(match[1], ". ")
				todo = append(todo, truncate(strings.TrimRight(item, " .;"), maxToDo))
			}
			continue
		}
		level, name, rest := 0, "", ""
		if match := heading.FindStringSubmatch(line); match != nil {
			level, name = len(match[1]), match[2]
		} else if match := boldLine.FindStringSubmatch(line); match != nil {
			level, name, rest = 7, match[1], match[2]
		}
		if level > 0 {
			if skipping && level > skipLevel {
				continue
			}
			name = strings.Trim(strings.ReplaceAll(strings.TrimSpace(name), "`", ""), "*_ :.")
			skipping, skipLevel = checkingSection.MatchString(name), level
			if !skipping {
				sections = append(sections, section{name: name, lines: []string{rest}})
			}
			continue
		}
		if !skipping {
			last := &sections[len(sections)-1]
			last.lines = append(last.lines, listMark.ReplaceAllString(line, ""))
		}
	}

	// The opening stays first; then what is left to do and what blocks.
	type part struct {
		text     string
		blocking bool
	}
	render := func(piece section) string {
		text := strings.Join(piece.lines, " ")
		text = markdownLink.ReplaceAllString(text, "$1")
		text = htmlTag.ReplaceAllString(text, " ")
		text = bareURL.ReplaceAllString(text, " ")
		text = strings.NewReplacer("**", "", "__", "", "`", "").Replace(text)
		text = strings.TrimSpace(spaces.ReplaceAllString(text, " "))
		if text == "" {
			return ""
		}
		if piece.name != "" {
			text = piece.name + ": " + text
		}
		return text
	}
	parts := []part{}
	add := func(piece section, blocking bool) {
		if text := render(piece); text != "" {
			parts = append(parts, part{text, blocking})
		}
	}
	add(sections[0], false)
	if len(todo) > 0 {
		add(section{name: "Still to do", lines: []string{strings.Join(todo, "; ")}}, true)
	}
	for _, piece := range sections[1:] {
		if blockingSection.MatchString(piece.name) {
			add(piece, true)
		}
	}
	for _, piece := range sections[1:] {
		if !blockingSection.MatchString(piece.name) {
			add(piece, false)
		}
	}
	if len(parts) == 0 {
		return ""
	}

	// Blocking sections take up to their larger share first; the others split
	// what is left evenly.
	left, others := maxDescription, 0
	for index, piece := range parts {
		if piece.blocking {
			parts[index].text = clip(piece.text, blockingShare)
			left -= utf8.RuneCountInString(parts[index].text)
		} else {
			others++
		}
	}
	if others > 0 {
		share := max(minSection, left/others)
		for index, piece := range parts {
			if !piece.blocking {
				parts[index].text = clip(piece.text, share)
			}
		}
	}
	texts := make([]string, len(parts))
	for index, piece := range parts {
		texts[index] = piece.text
	}
	return truncate(strings.Join(texts, " "), maxDescription)
}

// clip cuts text to limit characters, marking the cut.
func clip(text string, limit int) string {
	if cut := truncate(text, limit); cut != text {
		return cut + "…"
	}
	return text
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

type ghUser struct {
	Login string `json:"login"`
	Name  string `json:"name"`
	ID    int64  `json:"id"`
}

// Who is signed in to gh rarely changes, and asking GitHub costs half a
// second that every other request waits for. So the answer is kept for as
// long as gh signs in with the same token. `gh auth token` gives the token gh
// uses now, from the keyring, its config or GH_TOKEN, in under a tenth of a
// second and without asking GitHub, and it changes with `gh auth switch`. The
// page's status and its snapshots check the account on every request, so the
// token itself is read at most every few seconds. Only a digest of it is
// kept. Where gh gives no token to tell by, the answer is kept for an hour.
const (
	viewerKept = time.Hour
	tokenKept  = 5 * time.Second
	// tokenRead bounds reading it, which reads the keyring at worst.
	tokenRead = 10 * time.Second
)

var viewerMemo struct {
	sync.Mutex
	user ghUser
	at   time.Time
	// token is the digest of the token user was asked with, and current the
	// one read at currentAt.
	token     string
	current   string
	currentAt time.Time
}

func whoAmI(ctx context.Context) (ghUser, error) {
	viewerMemo.Lock()
	defer viewerMemo.Unlock()
	token := signedIn(ctx)
	if viewerMemo.user.Login != "" && viewerMemo.token == token && (token != "" || time.Since(viewerMemo.at) < viewerKept) {
		return viewerMemo.user, nil
	}
	var user ghUser
	if err := ghJSON(ctx, &user, "api", "user"); err != nil {
		return ghUser{}, err
	}
	if user.Name == "" {
		user.Name = user.Login
	}
	viewerMemo.user, viewerMemo.at, viewerMemo.token = user, time.Now(), token
	return user, nil
}

// isViewer says login is the account gh signs in with now, or that gh cannot
// say who is, in which case a snapshot is shown as it is.
func isViewer(ctx context.Context, login string) bool {
	viewer, err := whoAmI(ctx)
	return err != nil || viewer.Login == login
}

// signedIn is a digest of the token gh signs in with now. When gh does not
// say, the account is taken not to have changed and the digest read before
// stands. The read is not the request's: one given up on half way would
// otherwise look like a change of account too. It is called with viewerMemo
// held.
func signedIn(ctx context.Context) string {
	if time.Since(viewerMemo.currentAt) < tokenKept {
		return viewerMemo.current
	}
	read, cancel := context.WithTimeout(context.WithoutCancel(ctx), tokenRead)
	defer cancel()
	if out, err := run(read, "", "gh", "auth", "token"); err == nil {
		sum := sha256.Sum256(bytes.TrimSpace(out))
		viewerMemo.current = hex.EncodeToString(sum[:])
	}
	viewerMemo.currentAt = time.Now()
	return viewerMemo.current
}

// collect builds a snapshot in parts and hands it to `publish` each time a
// part lands, so the page shows what its reader refreshes for without waiting
// for the rest. Open pull requests, notifications and the newest CI runs come
// first. Merged pull requests and releases, which change less and matter less
// from one minute to the next, start once those are in.
//
// `previous` may be nil. Until a part lands the snapshot shows that part as
// the previous snapshot had it, and what GitHub no longer needs asking for is
// carried over: merged pull requests and finished CI runs.
func collect(ctx context.Context, repo Repo, previous *Snapshot, settings Settings, source historyCopy, wait historyWait, progress func(string), publish func(*Snapshot) error) (*Snapshot, error) {
	// A snapshot of another repository says nothing about this one.
	if previous != nil && previous.Repo != repo.Slug() {
		previous = nil
	}
	now := time.Now().UTC()
	stamp := now.Format(time.RFC3339)
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil, err
	}
	// Nor does one made for another account, before `gh auth switch`: its
	// notifications and "yours" are that account's.
	if previous != nil && previous.Viewer.Login != viewer.Login {
		previous = nil
	}

	c := &collector{repo: repo, viewerID: viewer.ID, progress: progress, slots: make(chan struct{}, detailRequests), people: map[string]Person{}}
	// Reading history fetches the default branch first, which takes a second or
	// two, or longer when there is no copy of it yet. Nothing needs it until the
	// first pull request is shaped, so it runs beside the first requests to GitHub.
	emails := sync.OnceValue(func() map[string]bool {
		return myEmails(ctx, repo, viewer.Login, viewer.ID, settings.commitEmails())
	})
	c.history = sync.OnceValue(func() fileHistory {
		return loadFileHistory(ctx, source, wait, emails())
	})
	go c.history()
	// ownedFor is what the marks are computed for: nothing without history.
	ownedFor := func() string {
		if c.history() == nil {
			return ""
		}
		return addressesKey(emails())
	}

	snapshot := &Snapshot{
		GeneratedAt: stamp, Repo: repo.Slug(), Viewer: Viewer{Login: viewer.Login, Name: viewer.Name}, Branches: repo.Branches,
		People: map[string]Person{}, OpenPRs: []PR{}, MergedPRs: []PR{}, CI: []Workflow{},
		Notifications: []Notification{}, Releases: []Release{}, ReleasePRs: []ReleasePR{}, Alerts: []Alert{},
		Issues: []Issue{},
	}
	manifests := settings.manifests()
	// Issues are only collected for someone who gave gh hud a Linear key.
	// Until the first reading lands the tracker is there with no date, which
	// the page reads as on its way.
	linear, _ := linearKey(ctx)
	if linear != "" {
		snapshot.Tracker = &Tracker{Source: "linear", Teams: []string{}}
	}
	known := []int{}
	if previous != nil {
		snapshot.Ownership, snapshot.OwnershipKey = previous.Ownership, previous.OwnershipKey
		snapshot.OpenPRs, snapshot.Notifications = previous.OpenPRs, previous.Notifications
		snapshot.MergedPRs, snapshot.MergedAsOf = previous.MergedPRs, previous.MergedAsOf
		snapshot.CI, snapshot.CIAsOf, snapshot.CIReadAt = previous.CI, previous.CIAsOf, previous.CIReadAt
		snapshot.Releases, snapshot.ReleasePRs, snapshot.AheadOfRelease = previous.Releases, previous.ReleasePRs, previous.AheadOfRelease
		// Alerts for other manifests than the ones now watched are not shown
		// while the new ones are on their way.
		if slices.Equal(previous.AlertsFor, manifests) && previous.Alerts != nil {
			snapshot.Alerts, snapshot.AlertsFor = previous.Alerts, previous.AlertsFor
		}
		if linear != "" && previous.Tracker != nil && previous.Tracker.Source == "linear" && previous.Issues != nil {
			snapshot.Issues, snapshot.Tracker = previous.Issues, previous.Tracker
		}
		// A snapshot from before collections came in parts was whole as of its date.
		if previous.Revision == 0 {
			snapshot.MergedAsOf = previous.GeneratedAt
		}
		for login, person := range previous.People {
			c.people[login] = person
		}
		for _, pr := range previous.OpenPRs {
			known = append(known, pr.Number)
		}
	}

	var (
		mu      sync.Mutex
		saveErr error
	)
	// The first collection has nothing to show in place of a part that has not
	// landed, and a page that says there are no open pull requests is wrong
	// for as long as they take. So it is not published until the first round
	// is in.
	holding := previous == nil
	// land puts one part into the snapshot and publishes it.
	land := func(part func(*Snapshot)) {
		mu.Lock()
		defer mu.Unlock()
		part(snapshot)
		if holding {
			return
		}
		snapshot.Revision++
		c.mu.Lock()
		snapshot.People = maps.Clone(c.people)
		c.mu.Unlock()
		if err := publish(snapshot); err != nil && saveErr == nil {
			saveErr = err
		}
	}
	// together runs the tasks side by side and returns the first failure.
	together := func(tasks ...func() error) error {
		errs := make([]error, len(tasks))
		var wait sync.WaitGroup
		for index, task := range tasks {
			wait.Add(1)
			go func() {
				defer wait.Done()
				errs[index] = task()
			}()
		}
		wait.Wait()
		return errors.Join(errs...)
	}

	allRuns := func() error {
		workflows, err := c.allRuns(ctx)
		if err == nil {
			land(func(s *Snapshot) { s.CI, s.CIAsOf, s.CIReadAt = workflows, stamp, stamp })
		}
		return err
	}
	// Every run is due a reading when none are held or the last was a while ago.
	rereadRuns := true
	if previous != nil {
		if read, err := time.Parse(time.RFC3339, previous.CIReadAt); err == nil && now.Sub(read) < ciReadEvery {
			rereadRuns = false
		}
	}

	first := together(
		func() error {
			open, err := c.fetchOpen(ctx, known)
			if err == nil {
				land(func(s *Snapshot) { s.OpenPRs, s.Ownership, s.OwnershipKey = open, c.history() != nil, ownedFor() })
			}
			return err
		},
		func() error {
			notifications, err := c.fetchNotifications(ctx)
			if err == nil {
				land(func(s *Snapshot) { s.Notifications = notifications })
			}
			return err
		},
		func() error {
			// The health of CI right now only needs the new runs. With runs
			// held, reading all of them again can wait for the second round.
			if previous != nil {
				if workflows, ok := c.newRuns(ctx, previous); ok {
					land(func(s *Snapshot) { s.CI, s.CIAsOf = workflows, stamp })
					return nil
				}
			}
			rereadRuns = false
			return allRuns()
		},
	)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if holding {
		if first != nil {
			return nil, first
		}
		mu.Lock()
		holding = false
		mu.Unlock()
		land(func(*Snapshot) {})
	}
	second := together(
		func() error {
			history := c.history()
			windowStart := now.AddDate(0, 0, -mergedWindowDays)
			since := windowStart
			carried := []PR{}
			if last, err := time.Parse(time.RFC3339, snapshot.MergedAsOf); err == nil && last.After(windowStart) {
				switch {
				case previous.Ownership == (history != nil) && previous.OwnershipKey == ownedFor():
					carried = previous.MergedPRs
				case history == nil:
					// Without history nothing says whose files a pull request touches,
					// and the ones carried over should not say so either.
					for _, pr := range previous.MergedPRs {
						pr.TouchesMine = []Touch{}
						carried = append(carried, pr)
					}
				}
				// Ownership is computed from a pull request's files when it is shaped.
				// A snapshot made without history has none to lend to one made with
				// it, and one made for other addresses marked other pull requests,
				// so those are all asked for again.
				if len(carried) > 0 {
					since = last.AddDate(0, 0, -1)
				}
			}
			have := map[int]bool{}
			for _, pr := range carried {
				have[pr.Number] = true
			}
			merged, err := c.fetchMerged(ctx, since, have)
			if err == nil {
				land(func(s *Snapshot) {
					s.MergedPRs, s.MergedAsOf = mergeMerged(merged, carried, windowStart), stamp
					s.Ownership, s.OwnershipKey = history != nil, ownedFor()
				})
			}
			return err
		},
		func() error {
			releases, err := c.fetchReleases(ctx)
			if err == nil {
				land(func(s *Snapshot) {
					s.Releases, s.ReleasePRs, s.AheadOfRelease = releases.releases, releases.prs, releases.ahead
				})
			}
			return err
		},
		func() error {
			if !rereadRuns {
				return nil
			}
			return allRuns()
		},
		func() error {
			if len(manifests) == 0 {
				return nil
			}
			alerts, err := c.fetchAlerts(ctx, manifests)
			switch {
			case err == nil:
				land(func(s *Snapshot) { s.Alerts, s.AlertsFor = alerts, manifests })
			case refused.MatchString(err.Error()):
				// Not everyone may read a repository's alerts. The dashboard is
				// whole without them, so this is not a failed collection.
				land(func(s *Snapshot) { s.Alerts, s.AlertsFor = []Alert{}, nil })
			}
			return nil
		},
		func() error {
			if linear == "" {
				return nil
			}
			mu.Lock()
			want := wantFromLinear(settings.Linear, snapshot.OpenPRs, snapshot.MergedPRs, now)
			mu.Unlock()
			people := func() map[string]Person {
				c.fillIDs(ctx)
				c.mu.Lock()
				defer c.mu.Unlock()
				return maps.Clone(c.people)
			}
			issues, more, err := linearIssues(ctx, linear, repo, want, viewer, people, settings.Linear.People)
			switch {
			case err == nil:
				land(func(s *Snapshot) {
					s.Issues, s.Tracker = issues, &Tracker{Source: "linear", Teams: want.teams, AsOf: stamp, More: more}
				})
			case errors.Is(err, errLinearRefused):
				// Nothing read with a key Linear no longer takes is shown as current.
				land(func(s *Snapshot) {
					s.Issues, s.Tracker = []Issue{}, &Tracker{Source: "linear", Teams: want.teams, Error: linearRefusedText}
				})
			case ctx.Err() == nil:
				// The dashboard is whole without issues, so Linear being down is
				// not a failed collection. The issues read before stay, with why
				// they are not newer.
				land(func(s *Snapshot) {
					tracker := *s.Tracker
					tracker.Error = err.Error()
					s.Tracker = &tracker
				})
			}
			return nil
		},
	)
	if err := errors.Join(first, second, saveErr); err != nil {
		return nil, err
	}
	return snapshot, nil
}

func mergeMerged(fresh, carried []PR, windowStart time.Time) []PR {
	seen := map[int]bool{}
	all := []PR{}
	for _, pr := range append(fresh, carried...) {
		mergedAt, err := time.Parse(time.RFC3339, pr.MergedAt)
		if seen[pr.Number] || err != nil || mergedAt.Before(windowStart) {
			continue
		}
		seen[pr.Number] = true
		all = append(all, pr)
	}
	sort.SliceStable(all, func(a, b int) bool { return all[a].MergedAt > all[b].MergedAt })
	return all
}

// sortedKeys lists a set in order, so two sets can be compared.
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
