package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The view of all repositories is one page of what needs the viewer across
// every repository they can see: their own open pull requests, the ones
// waiting on their review or one of their teams', and their whole GitHub
// inbox. It is collected by searching all of GitHub rather than repository by
// repository, so nothing is opened, no history is copied, and a pull
// request's files are never marked as the viewer's here.

const (
	// allFile is where the view's snapshot is kept: a file at the top of the
	// data folder. Each repository is a folder two levels down, and no owner
	// can be called this, since GitHub's logins have no dots.
	allFile = "all.json"
	// notificationPages bounds how much of the inbox is read, a hundred
	// threads a page. An inbox longer than that is not read to the end.
	notificationPages = 3
)

// AllSnapshot is the view's snapshot. A part that has not landed yet has no
// AsOf, so the page can tell "not collected yet" from "none".
type AllSnapshot struct {
	GeneratedAt       string            `json:"generatedAt"`
	Revision          int               `json:"revision"`
	Viewer            Viewer            `json:"viewer"`
	People            map[string]Person `json:"people"`
	PRs               []AllPR           `json:"prs"`
	PRsAsOf           string            `json:"prsAsOf"`
	Notifications     []AllNotification `json:"notifications"`
	NotificationsAsOf string            `json:"notificationsAsOf"`
	// Capped says a part is not whole: GitHub's search returns a thousand
	// results at most, and only notificationPages of the inbox are read.
	Capped Capped `json:"capped"`
	// Unreadable is how many of the pull requests the searches found GitHub
	// would not show, as it does for an organization that enforces SAML
	// single sign-on the token gh signs in with is not authorized for. They
	// are left out of PRs, and may need the viewer all the same.
	Unreadable int `json:"unreadable"`
	// Tracker is what the repositories' own snapshots know of the issue keys
	// in the titles here, and is nil when none of them has a tracker.
	Tracker *AllTracker `json:"tracker,omitempty"`
}

// AllTracker is what the view needs to show an issue key in a title as a
// link to its issue. Nothing is asked of the tracker for it: it is read from
// the snapshots of the repositories the titles are in, as they were last
// collected, so a repository never opened in gh hud adds nothing.
type AllTracker struct {
	Source string `json:"source"`
	// Teams are the teams those repositories' issues were read for. A key is
	// taken for an issue only when it is one of theirs.
	Teams []string `json:"teams"`
	// IssueURL is the address of an issue, with {id} where its key goes.
	IssueURL string `json:"issueUrl"`
	// Issues are the issues the titles name, of those the snapshots hold.
	Issues []Issue `json:"issues"`
}

// namedKeys is the issue keys the view's titles name, by repository.
func namedKeys(view *AllSnapshot) map[string]map[string]bool {
	named := map[string]map[string]bool{}
	note := func(repo, title string) {
		if named[repo] == nil {
			named[repo] = map[string]bool{}
		}
		for _, key := range trackerKey.FindAllString(title, -1) {
			named[repo][key] = true
		}
	}
	for _, pr := range view.PRs {
		note(pr.Repo, pr.Title)
	}
	for _, n := range view.Notifications {
		note(n.Repo, n.Title)
	}
	return named
}

// savedTracker reads, for each repository with a title in view, what its
// snapshot says of its tracker, where snapshotOf gives a repository's
// snapshot or nil. known are issues read since, as the view itself last had
// them from the tracker: of two readings of an issue the one the tracker
// updated later is kept, so a part of the view landing does not set an issue
// back to what a repository's older snapshot says of it.
func savedTracker(view *AllSnapshot, snapshotOf func(slug string) *Snapshot, known []Issue) *AllTracker {
	named := namedKeys(view)
	tracker := &AllTracker{Teams: []string{}, Issues: []Issue{}}
	at := map[string]int{}
	tell := func(issue Issue) {
		issue.PRs = []int{}
		if i, ok := at[issue.Key]; !ok {
			at[issue.Key] = len(tracker.Issues)
			tracker.Issues = append(tracker.Issues, issue)
		} else if issue.UpdatedAt >= tracker.Issues[i].UpdatedAt {
			tracker.Issues[i] = issue
		}
	}
	anywhere := map[string]bool{}
	for _, repo := range slices.Sorted(maps.Keys(named)) {
		snapshot := snapshotOf(repo)
		if snapshot == nil || snapshot.Tracker == nil {
			continue
		}
		maps.Copy(anywhere, named[repo])
		tracker.Source = snapshot.Tracker.Source
		for _, team := range snapshot.Tracker.Teams {
			if !slices.Contains(tracker.Teams, team) {
				tracker.Teams = append(tracker.Teams, team)
			}
		}
		for _, issue := range snapshot.Issues {
			// The tracker's addresses hold the key, so one of them gives the
			// address of an issue no snapshot told of.
			if at := strings.Index(issue.URL, "/issue/"+issue.Key); at >= 0 && tracker.IssueURL == "" {
				tracker.IssueURL = issue.URL[:at] + "/issue/{id}"
			}
			if named[repo][issue.Key] {
				tell(issue)
			}
		}
	}
	if len(tracker.Teams) == 0 {
		return nil
	}
	for _, issue := range known {
		if team, _, _ := strings.Cut(issue.Key, "-"); anywhere[issue.Key] && slices.Contains(tracker.Teams, team) {
			tell(issue)
		}
	}
	return tracker
}

// freshIssues asks the tracker for the issues the view's titles name, in
// the teams the repositories' snapshots gave, as they are now. It is one
// request for the lot, and asks nothing when no title names one.
func freshIssues(ctx context.Context, key string, view *AllSnapshot, teams []string) ([]Issue, error) {
	want := linearWant{teams: teams, linked: map[string][]int{}, onlyLinked: true}
	for _, keys := range namedKeys(view) {
		for named := range keys {
			parts := keyParts.FindStringSubmatch(named)
			if parts == nil || !slices.Contains(teams, parts[1]) {
				continue
			}
			if number, err := strconv.Atoi(parts[2]); err == nil && !slices.Contains(want.linked[parts[1]], number) {
				want.linked[parts[1]] = append(want.linked[parts[1]], number)
			}
		}
	}
	if len(want.linked) == 0 {
		return nil, nil
	}
	for _, numbers := range want.linked {
		sort.Ints(numbers)
	}
	nodes, _, _, err := readLinear(ctx, key, want)
	if err != nil {
		return nil, err
	}
	issues := make([]Issue, 0, len(nodes))
	for _, node := range nodes {
		issues = append(issues, shapeLinear(node, Repo{}, linearPeople{}))
	}
	return issues, nil
}

// savedSnapshot is a repository's snapshot as its folder holds it, by the
// repository's "owner/name".
func savedSnapshot(slug string) *Snapshot {
	owner, name, ok := strings.Cut(slug, "/")
	if !ok {
		return nil
	}
	return storeOf(Repo{Owner: owner, Name: name}).snapshot()
}

type Capped struct {
	PRs           bool `json:"prs"`
	Notifications bool `json:"notifications"`
}

// AllPR is an open pull request as a repository's snapshot has it, with the
// repository it is in.
type AllPR struct {
	PR
	Repo string `json:"repo"`
	// Asked is "you" when a review is asked of the viewer by name, "team" when
	// only of one of their teams, and "" for the viewer's own pull requests.
	Asked string `json:"asked"`
	// CrossRepository says its head branch is in another repository, a fork,
	// and DefaultBranch is its repository's default branch.
	CrossRepository bool   `json:"isCrossRepository"`
	DefaultBranch   string `json:"defaultBranch"`
}

type AllNotification struct {
	Notification
	Repo string `json:"repo"`
}

func loadAll() *AllSnapshot {
	snapshot, _ := readAll()
	return snapshot
}

func readAll() (*AllSnapshot, []byte) {
	raw, err := os.ReadFile((&Store{dir: rootDir()}).path(allFile))
	if err != nil {
		return nil, nil
	}
	var snapshot AllSnapshot
	if json.Unmarshal(raw, &snapshot) != nil {
		return nil, nil
	}
	return &snapshot, raw
}

// viewersAll is the view's snapshot, and the file it was read from, when it
// was made for the account gh is signed in to now. After `gh auth switch` the
// one saved is another account's, and is not shown until a part collected
// for this one lands. The account is the one collections use, kept for an
// hour, so this asks GitHub at most as often as they do. When gh cannot say
// who is signed in, the snapshot is shown as it is.
func viewersAll(ctx context.Context) (*AllSnapshot, []byte) {
	snapshot, raw := readAll()
	if snapshot == nil {
		return nil, nil
	}
	if !isViewer(ctx, snapshot.Viewer.Login) {
		return nil, nil
	}
	return snapshot, raw
}

func saveAll(snapshot *AllSnapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	// Started with no repository, gh hud may not have made its folder yet.
	if err := os.MkdirAll(rootDir(), 0o700); err != nil {
		return err
	}
	return (&Store{dir: rootDir()}).write(allFile, raw)
}

// collectAll builds the view's snapshot in two parts, pull requests and
// notifications, asked for side by side and each published as it lands. Until
// a part lands the snapshot shows it as the previous one had it.
func collectAll(ctx context.Context, progress func(string)) (*AllSnapshot, error) {
	previous := loadAll()
	now := time.Now().UTC()
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil, err
	}
	// No history is read, so shaping marks no file as the viewer's.
	c := &collector{viewerID: viewer.ID, progress: progress, slots: make(chan struct{}, detailRequests), people: map[string]Person{},
		history: func() fileHistory { return nil }}
	snapshot := &AllSnapshot{GeneratedAt: now.Format(time.RFC3339), Viewer: Viewer{Login: viewer.Login, Name: viewer.Name},
		People: map[string]Person{}, PRs: []AllPR{}, Notifications: []AllNotification{}}
	// A snapshot made for another account, before `gh auth switch`, is not this one's.
	if previous != nil && previous.Viewer.Login == viewer.Login {
		snapshot.PRs, snapshot.PRsAsOf = previous.PRs, previous.PRsAsOf
		snapshot.Notifications, snapshot.NotificationsAsOf = previous.Notifications, previous.NotificationsAsOf
		snapshot.Capped, snapshot.Unreadable = previous.Capped, previous.Unreadable
		snapshot.Tracker = previous.Tracker
		maps.Copy(c.people, previous.People)
	}

	var (
		mu      sync.Mutex
		saveErr error
	)
	land := func(part func(*AllSnapshot)) {
		mu.Lock()
		defer mu.Unlock()
		part(snapshot)
		var known []Issue
		if snapshot.Tracker != nil {
			known = snapshot.Tracker.Issues
		}
		snapshot.Tracker = savedTracker(snapshot, savedSnapshot, known)
		snapshot.Revision++
		c.mu.Lock()
		snapshot.People = maps.Clone(c.people)
		c.mu.Unlock()
		if err := saveAll(snapshot); err != nil && saveErr == nil {
			saveErr = err
		}
	}
	errs := make([]error, 2)
	var wait sync.WaitGroup
	wait.Add(2)
	go func() {
		defer wait.Done()
		prs, capped, unreadable, err := c.searchPRs(ctx, viewer.Login, now)
		if errs[0] = err; err == nil {
			land(func(s *AllSnapshot) {
				s.PRs, s.PRsAsOf, s.Capped.PRs, s.Unreadable = prs, now.Format(time.RFC3339), capped, unreadable
			})
		}
	}()
	go func() {
		defer wait.Done()
		notifications, capped, err := c.inbox(ctx)
		if errs[1] = err; err == nil {
			land(func(s *AllSnapshot) {
				s.Notifications, s.NotificationsAsOf, s.Capped.Notifications = notifications, now.Format(time.RFC3339), capped
			})
		}
	}()
	wait.Wait()
	// Both parts are on the page by now, with each issue key as the
	// repositories' snapshots last had its issue. What the tracker says of
	// those issues today follows as a part of its own, so asking holds up
	// nothing. The view is whole without it: with no key, or the tracker
	// down, the issues stay as they were.
	mu.Lock()
	var teams []string
	if snapshot.Tracker != nil {
		teams = snapshot.Tracker.Teams
	}
	mu.Unlock()
	if key, _ := linearKey(ctx); key != "" && len(teams) > 0 {
		if issues, err := freshIssues(ctx, key, snapshot, teams); err == nil && len(issues) > 0 {
			land(func(s *AllSnapshot) {
				tracker := *s.Tracker
				tracker.Issues = issues
				s.Tracker = &tracker
			})
		}
	}
	if err := errors.Join(errs[0], errs[1], saveErr); err != nil {
		return nil, err
	}
	return snapshot, nil
}

// searchIDsQuery lists what a search finds by node id alone. Asking it for
// each pull request's details as well took six seconds for forty, where
// asking for the ids and then the details five at a time, side by side, took
// two and a half.
const searchIDsQuery = `
query($q: String!, $cursor: String) {
  search(query: $q, type: ISSUE, first: 100, after: $cursor) {
    issueCount
    pageInfo { hasNextPage endCursor }
    nodes { ... on PullRequest { id } }
  }
}`

// allFields is what is asked of each pull request: what a repository's
// collector asks of an open one, the repository it is in, and what says
// whether it is based on another's branch: whether its head is in another
// repository, a fork, and its repository's default branch.
const allFields = openFields + ` repository { nameWithOwner } isCrossRepository baseRepository { defaultBranchRef { name } } `

// searchIDs is every pull request a search finds, up to the thousand GitHub's
// search returns, and whether it found more than that.
func searchIDs(ctx context.Context, query string) ([]string, bool, error) {
	ids := []string{}
	cursor := ""
	for {
		var data struct {
			Search struct {
				IssueCount int `json:"issueCount"`
				PageInfo   struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []struct {
					ID string `json:"id"`
				} `json:"nodes"`
			} `json:"search"`
		}
		if err := graphql(ctx, searchIDsQuery, map[string]string{"q": query, "cursor": cursor}, &data); err != nil {
			return nil, false, err
		}
		for _, node := range data.Search.Nodes {
			if node.ID != "" {
				ids = append(ids, node.ID)
			}
		}
		if !data.Search.PageInfo.HasNextPage {
			return ids, data.Search.IssueCount > len(ids), nil
		}
		cursor = data.Search.PageInfo.EndCursor
	}
}

// byIDQuery asks for pull requests by node id. Ids are GitHub's own and
// quoted, so they can go in the query itself.
func byIDQuery(ids []string) string {
	quoted := make([]string, len(ids))
	for i, id := range ids {
		quoted[i] = strconv.Quote(id)
	}
	return "query { nodes(ids: [" + strings.Join(quoted, ", ") + "]) { ...pr } } fragment pr on PullRequest {" + allFields + "}"
}

// searchPRs is the viewer's open pull requests changed in the last
// authoredDays, and every open one, not a draft, that asks the viewer or one
// of their teams for a review, leaving out archived repositories. GitHub's
// review-requested also finds requests made of a team, so one search finds
// both, and the pull request's own requests say which. It also says whether
// a search found more than it returns, and how many GitHub would not show.
func (c *collector) searchPRs(ctx context.Context, login string, now time.Time) ([]AllPR, bool, int, error) {
	since := now.AddDate(0, 0, -authoredDays).Format("2006-01-02")
	searches := []string{
		"is:pr is:open archived:false author:@me updated:>=" + since,
		"is:pr is:open archived:false draft:false review-requested:@me",
	}
	found := make([][]string, len(searches))
	capped := make([]bool, len(searches))
	errs := make([]error, len(searches))
	var wait sync.WaitGroup
	for i, query := range searches {
		wait.Add(1)
		go func() {
			defer wait.Done()
			found[i], capped[i], errs[i] = searchIDs(ctx, query)
		}()
	}
	wait.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, false, 0, err
	}
	ids := []string{}
	seen := map[string]bool{}
	for _, id := range append(found[0], found[1]...) {
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}

	var (
		mu         sync.Mutex
		prs        = []AllPR{}
		unreadable int
	)
	c.progress(fmt.Sprintf("pull requests: 0 of %d", len(ids)))
	err := c.inBatches(len(ids), func(lo, hi int) error {
		var data struct {
			Nodes []*struct {
				gqlPR
				Repository struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
				IsCrossRepository bool `json:"isCrossRepository"`
				BaseRepository    *struct {
					DefaultBranchRef *struct {
						Name string `json:"name"`
					} `json:"defaultBranchRef"`
				} `json:"baseRepository"`
			} `json:"nodes"`
		}
		forbidden, err := graphqlPartial(ctx, byIDQuery(ids[lo:hi]), nil, &data)
		if err != nil {
			return err
		}
		// Only a pull request that did not come back is unreadable: an error on
		// a field inside one that did leaves the rest of it to show.
		for _, path := range forbidden {
			if len(path) != 2 || path[0] != "nodes" {
				continue
			}
			if i, ok := path[1].(float64); ok && int(i) < len(data.Nodes) && data.Nodes[int(i)] == nil {
				mu.Lock()
				unreadable++
				mu.Unlock()
			}
		}
		for _, node := range data.Nodes {
			// One merged or closed since the search is no longer open.
			if node == nil || node.State != "OPEN" {
				continue
			}
			pr := AllPR{PR: c.shapePR(node.gqlPR), Repo: node.Repository.NameWithOwner, CrossRepository: node.IsCrossRepository}
			if base := node.BaseRepository; base != nil && base.DefaultBranchRef != nil {
				pr.DefaultBranch = base.DefaultBranchRef.Name
			}
			switch {
			case pr.Author == login:
			case contains(pr.Requested, login):
				pr.Asked = "you"
			default:
				pr.Asked = "team"
			}
			mu.Lock()
			prs = append(prs, pr)
			c.progress(fmt.Sprintf("pull requests: %d of %d", len(prs), len(ids)))
			mu.Unlock()
		}
		return nil
	})
	if err != nil {
		return nil, false, 0, err
	}
	sort.Slice(prs, func(a, b int) bool { return prs[a].UpdatedAt > prs[b].UpdatedAt })
	return prs, capped[0] || capped[1], unreadable, nil
}

// inbox is the viewer's whole GitHub inbox, unread and read but not done, as
// far as notificationPages go, and whether it goes further.
func (c *collector) inbox(ctx context.Context) ([]AllNotification, bool, error) {
	notifications := []AllNotification{}
	capped := false
	for page := 1; page <= notificationPages; page++ {
		var raw []ghNotification
		if err := ghJSON(ctx, &raw, "api", fmt.Sprintf("notifications?all=true&is_done=false&per_page=100&page=%d", page)); err != nil {
			return nil, false, err
		}
		for _, item := range raw {
			notifications = append(notifications, AllNotification{Notification: c.shapeNotification(item), Repo: item.Repository.FullName})
		}
		// A full last page may not be the end.
		if len(raw) < 100 {
			break
		}
		capped = page == notificationPages
	}
	fillStatesAcross(ctx, notifications)
	return notifications, capped, nil
}

// refreshAllInbox is refreshInbox for the view of all repositories.
func refreshAllInbox(ctx context.Context) error {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return err
	}
	snapshot := loadAll()
	if snapshot == nil || snapshot.Viewer.Login != viewer.Login {
		return errNoSnapshot
	}
	asOf := time.Now().UTC().Format(time.RFC3339)
	notifications, capped, err := (&collector{viewerID: viewer.ID}).inbox(ctx)
	if err != nil {
		return err
	}
	snapshot.Notifications, snapshot.NotificationsAsOf, snapshot.Capped.Notifications = notifications, asOf, capped
	// A new notification can name an issue the view did not show before.
	var known []Issue
	if snapshot.Tracker != nil {
		known = snapshot.Tracker.Issues
	}
	snapshot.Tracker = savedTracker(snapshot, savedSnapshot, known)
	snapshot.Revision++
	return saveAll(snapshot)
}

// itemState is what GraphQL says of a pull request or an issue.
type itemState struct {
	State   string `json:"state"`
	IsDraft bool   `json:"isDraft"`
}

// statesChunk is how many repositories a request for notification states
// names once one naming all of them has failed.
const statesChunk = 15

// rateLimited matches what gh reports for GitHub's primary and secondary rate
// limits. Asking again in smaller pieces only uses up more of it.
var rateLimited = regexp.MustCompile(`(?i)rate limit|HTTP 429`)

// fillStatesAcross is fillStates for notifications from many repositories:
// one request, with one alias for each repository. A repository the viewer
// can no longer read comes back without states. When the request fails for
// another reason, such as a timeout or a 502, the repositories are asked
// statesChunk at a time, and a chunk that fails again is halved, so one
// failure does not leave every notification without a state: one about a
// merged pull request would then look as if it still needed the viewer. It
// stops at a rate limit, and when a request for one repository fails: that
// is GitHub failing, not the request's size, since a repository that is gone
// only goes without states. As for one repository, a state that cannot be
// had is left out rather than failing the collection.
func fillStatesAcross(ctx context.Context, notifications []AllNotification) {
	numbers := map[string][]int{}
	for _, n := range notifications {
		if n.Number != nil && n.Repo != "" && !slices.Contains(numbers[n.Repo], *n.Number) {
			numbers[n.Repo] = append(numbers[n.Repo], *n.Number)
		}
	}
	if len(numbers) == 0 {
		return
	}
	repos := slices.Sorted(maps.Keys(numbers))
	states := map[string]map[int]itemState{}
	stop := false
	var ask func(part []string)
	ask = func(part []string) {
		if stop {
			return
		}
		asked := map[string][]int{}
		for _, repo := range part {
			asked[repo] = numbers[repo]
		}
		found, err := askStates(ctx, asked)
		switch {
		case err == nil:
			maps.Copy(states, found)
			return
		case rateLimited.MatchString(err.Error()) || len(part) == 1:
			stop = true
			return
		}
		size := statesChunk
		if len(part) <= statesChunk {
			size = (len(part) + 1) / 2
		}
		for piece := range slices.Chunk(part, size) {
			ask(piece)
		}
	}
	ask(repos)
	for i := range notifications {
		n := &notifications[i]
		if n.Number == nil {
			continue
		}
		if found, ok := states[n.Repo][*n.Number]; ok {
			n.State = stateOf(found.State, found.IsDraft)
		}
	}
}

// askStates asks in one request what each numbered pull request or issue in
// each repository is now, by repository and number.
func askStates(ctx context.Context, numbers map[string][]int) (map[string]map[int]itemState, error) {
	repos := make([]string, 0, len(numbers))
	for repo := range numbers {
		repos = append(repos, repo)
	}
	sort.Strings(repos)
	var query strings.Builder
	query.WriteString("query {")
	for i, repo := range repos {
		owner, name, _ := strings.Cut(repo, "/")
		fmt.Fprintf(&query, " r%d: repository(owner: %s, name: %s) {", i, strconv.Quote(owner), strconv.Quote(name))
		for _, number := range numbers[repo] {
			fmt.Fprintf(&query, " n%d: issueOrPullRequest(number: %d) { ... on PullRequest { state isDraft } ... on Issue { state } }", number, number)
		}
		query.WriteString(" }")
	}
	query.WriteString(" }")
	var data map[string]map[string]*itemState
	if _, err := graphqlPartial(ctx, query.String(), nil, &data); err != nil {
		return nil, err
	}
	states := map[string]map[int]itemState{}
	for i, repo := range repos {
		states[repo] = map[int]itemState{}
		for _, number := range numbers[repo] {
			if found := data[fmt.Sprintf("r%d", i)][fmt.Sprintf("n%d", number)]; found != nil {
				states[repo][number] = *found
			}
		}
	}
	return states, nil
}
