package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Linear is the one thing gh hud reads that `gh` cannot reach, so it is
// the one place gh hud holds a secret: a Linear API key, which the viewer
// gives it and which only ever goes to Linear. Without a key nothing here
// runs and the dashboard is as it was.

// linearURL is a variable so that a test can stand in for Linear.
var linearURL = "https://api.linear.app/graphql"

const (
	// linearKeyEnv is where the key is looked for first, on any system.
	linearKeyEnv = "LINEAR_API_KEY"
	// On a Mac the key is otherwise kept in the Keychain under these names,
	// where `gh hud linear login` puts it.
	keychainService = "gh-hud"
	// oldKeychainService is where a key stored while this was gh pulse still
	// is. It is read when there is none under the new name, never written,
	// and removed with the other on logout.
	oldKeychainService = "gh-pulse"
	keychainAccount    = "linear"
	keychainRead       = 5 * time.Second

	linearPageSize = 100
	// linearPages bounds one reading. Issues come most recently updated
	// first, so what is left out of a longer list is the stalest.
	linearPages = 5
	// linkedDays is how long after its pull request merged an issue is still
	// asked for by name, which is how one left open behind it is noticed.
	linkedDays = 14
	// maxLinked bounds the issues asked for by name in one reading.
	maxLinked = 300
	// minTeamPRs is how many pull requests must name a team's issues before
	// that team is taken to be one this repository's work is tracked in.
	// Titles also say things like SHA-256, and one of those is not a team.
	minTeamPRs = 2
)

// LinearSettings is the `linear` part of context.json. All of it is optional.
type LinearSettings struct {
	// Teams are the keys of the Linear teams whose issues to show, such as
	// "ENG". With none, they are the teams whose issues this repository's pull
	// requests name.
	Teams []string `json:"teams"`
	// People says who in Linear is who on GitHub, for those gh hud cannot
	// match by itself: a Linear email address or name, then a GitHub login.
	People map[string]string `json:"people"`
}

// teams is the teams asked for by name, as Linear writes keys, without
// blanks or repeats and in order.
func (s LinearSettings) teams() []string {
	var keys []string
	for _, key := range s.Teams {
		if key = strings.ToUpper(strings.TrimSpace(key)); key != "" {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return dedupe(keys)
}

// linearKey is the viewer's Linear API key and, for telling them, where it
// was found. Both are empty when there is none, which is the usual case.
func linearKey(ctx context.Context) (key, from string) {
	if key := strings.TrimSpace(os.Getenv(linearKeyEnv)); key != "" {
		return key, "the " + linearKeyEnv + " environment variable"
	}
	if runtime.GOOS != "darwin" {
		return "", ""
	}
	for _, service := range []string{keychainService, oldKeychainService} {
		read, cancel := context.WithTimeout(ctx, keychainRead)
		out, err := run(read, "", "security", "find-generic-password", "-s", service, "-a", keychainAccount, "-w")
		cancel()
		if key := strings.TrimSpace(string(out)); err == nil && key != "" {
			return key, "your Keychain"
		}
	}
	return "", ""
}

// errLinearRefused is Linear turning the key down: revoked, mistyped, or
// not allowed to read.
var errLinearRefused = errors.New("Linear refused the API key")

var linearClient = &http.Client{Timeout: 30 * time.Second}

// askLinear sends one GraphQL query. Its errors are worded for the page,
// and never carry the key.
func askLinear(ctx context.Context, key, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, linearURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	// A personal API key goes as it is, without "Bearer".
	request.Header.Set("Authorization", key)
	response, err := linearClient.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("Linear could not be reached")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 32<<20))
	if err != nil {
		return errors.New("Linear's answer was cut short")
	}
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message    string `json:"message"`
			Extensions struct {
				Code string `json:"code"`
			} `json:"extensions"`
		} `json:"errors"`
	}
	readable := json.Unmarshal(raw, &answer) == nil
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return errLinearRefused
	}
	if readable && len(answer.Errors) > 0 {
		if answer.Errors[0].Extensions.Code == "AUTHENTICATION_ERROR" {
			return errLinearRefused
		}
		return fmt.Errorf("Linear said: %s", truncate(answer.Errors[0].Message, 200))
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("Linear answered with HTTP %d", response.StatusCode)
	}
	if !readable || len(answer.Data) == 0 {
		return errors.New("Linear's answer could not be read")
	}
	return json.Unmarshal(answer.Data, out)
}

// linearWant is what to ask Linear for on behalf of one repository.
type linearWant struct {
	// teams are the keys of the teams whose assigned work is asked for.
	teams []string
	// linked are the issues that pull requests name, by team and number,
	// asked for whatever state they are in.
	linked map[string][]int
	// onlyLinked leaves the teams' assigned work out, for the view of all
	// repositories, which shows issues only where a title names them.
	onlyLinked bool
}

var keyParts = regexp.MustCompile(`^([A-Z]{2,6})-(\d{2,6})$`)

// wantFromLinear works out what to ask from the issue keys on the
// repository's pull requests. The teams are the ones in context.json, or
// else those that enough pull requests name. The linked issues are the ones
// named by an open pull request or one merged in the last linkedDays, newest
// pull request first, in those teams.
func wantFromLinear(settings LinearSettings, open, merged []PR, now time.Time) linearWant {
	want := linearWant{teams: settings.teams(), linked: map[string][]int{}}
	if len(want.teams) == 0 {
		named := map[string]int{}
		for _, pr := range append(append([]PR{}, open...), merged...) {
			seen := map[string]bool{}
			for _, key := range pr.Linear {
				if parts := keyParts.FindStringSubmatch(key); parts != nil && !seen[parts[1]] {
					seen[parts[1]] = true
					named[parts[1]]++
				}
			}
		}
		for team, count := range named {
			if count >= minTeamPRs {
				want.teams = append(want.teams, team)
			}
		}
		sort.Strings(want.teams)
	}
	if want.teams == nil {
		want.teams = []string{}
	}

	recent := append([]PR{}, open...)
	since := now.AddDate(0, 0, -linkedDays)
	for _, pr := range merged {
		if at, err := time.Parse(time.RFC3339, pr.MergedAt); err == nil && at.After(since) {
			recent = append(recent, pr)
		}
	}
	sort.SliceStable(recent, func(a, b int) bool { return recent[a].UpdatedAt > recent[b].UpdatedAt })
	asked, count := map[string]bool{}, 0
	for _, pr := range recent {
		for _, key := range pr.Linear {
			parts := keyParts.FindStringSubmatch(key)
			if parts == nil || asked[key] || !slices.Contains(want.teams, parts[1]) || count == maxLinked {
				continue
			}
			number, err := strconv.Atoi(parts[2])
			if err != nil {
				continue
			}
			asked[key] = true
			count++
			want.linked[parts[1]] = append(want.linked[parts[1]], number)
		}
	}
	for _, numbers := range want.linked {
		sort.Ints(numbers)
	}
	return want
}

// filter is the want as Linear's issue filter: work that is in progress or
// to do and assigned to someone in the teams, or any issue that a pull
// request names.
//
// Each alternative is an explicit `and` of one condition apiece. Linear
// reads several conditions written side by side inside an `or` as
// alternatives too, which made the first version of this ask for every issue
// in the team.
func (w linearWant) filter() map[string]any {
	all := func(conditions ...map[string]any) map[string]any {
		return map[string]any{"and": conditions}
	}
	either := []map[string]any{}
	if !w.onlyLinked {
		either = append(either, all(
			map[string]any{"team": map[string]any{"key": map[string]any{"in": w.teams}}},
			map[string]any{"state": map[string]any{"type": map[string]any{"in": []string{"started", "unstarted"}}}},
			map[string]any{"assignee": map[string]any{"null": false}},
		))
	}
	for _, team := range w.teams {
		if numbers := w.linked[team]; len(numbers) > 0 {
			either = append(either, all(
				map[string]any{"team": map[string]any{"key": map[string]any{"eq": team}}},
				map[string]any{"number": map[string]any{"in": numbers}},
			))
		}
	}
	return map[string]any{"or": either}
}

// The attachments asked for are the ones on GitHub, which is where Linear's
// GitHub integration records an issue's pull requests.
const linearIssuesQuery = `
query($filter: IssueFilter, $first: Int!, $cursor: String) {
  viewer { id }
  issues(filter: $filter, first: $first, after: $cursor, orderBy: updatedAt) {
    pageInfo { hasNextPage endCursor }
    nodes {
      identifier title url priority createdAt updatedAt startedAt completedAt canceledAt
      state { name type }
      assignee { id name displayName email gitHubUserId }
      attachments(first: 20, filter: { url: { startsWith: "https://github.com/" } }) { nodes { url } }
    }
  }
}`

type linearUser struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	// GitHubUserID is the number of the GitHub account the user connected to
	// Linear, for those who did.
	GitHubUserID string `json:"gitHubUserId"`
}

type linearIssue struct {
	Identifier  string  `json:"identifier"`
	Title       string  `json:"title"`
	URL         string  `json:"url"`
	Priority    float64 `json:"priority"`
	CreatedAt   string  `json:"createdAt"`
	UpdatedAt   string  `json:"updatedAt"`
	StartedAt   string  `json:"startedAt"`
	CompletedAt string  `json:"completedAt"`
	CanceledAt  string  `json:"canceledAt"`
	State       struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"state"`
	Assignee    *linearUser `json:"assignee"`
	Attachments struct {
		Nodes []struct {
			URL string `json:"url"`
		} `json:"nodes"`
	} `json:"attachments"`
}

// readLinear asks Linear for the wanted issues, most recently updated
// first, and for who the key belongs to. `more` says Linear had more than
// linearPages of them. With no teams to ask about it asks nothing.
func readLinear(ctx context.Context, key string, want linearWant) (issues []linearIssue, viewerID string, more bool, err error) {
	if len(want.teams) == 0 {
		return nil, "", false, nil
	}
	seen := map[string]bool{}
	cursor := ""
	for page := 0; page < linearPages; page++ {
		vars := map[string]any{"filter": want.filter(), "first": linearPageSize}
		if cursor != "" {
			vars["cursor"] = cursor
		}
		var data struct {
			Viewer struct {
				ID string `json:"id"`
			} `json:"viewer"`
			Issues struct {
				PageInfo struct {
					HasNextPage bool   `json:"hasNextPage"`
					EndCursor   string `json:"endCursor"`
				} `json:"pageInfo"`
				Nodes []linearIssue `json:"nodes"`
			} `json:"issues"`
		}
		if err := askLinear(ctx, key, linearIssuesQuery, vars, &data); err != nil {
			return nil, "", false, err
		}
		viewerID = data.Viewer.ID
		for _, issue := range data.Issues.Nodes {
			// An issue updated between two pages moves to the front and can be listed again.
			if !seen[issue.Identifier] {
				seen[issue.Identifier] = true
				issues = append(issues, issue)
			}
		}
		if more = data.Issues.PageInfo.HasNextPage; !more || data.Issues.PageInfo.EndCursor == "" {
			break
		}
		cursor = data.Issues.PageInfo.EndCursor
	}
	return issues, viewerID, more, nil
}

// linearPeople says which GitHub login a Linear user is.
type linearPeople struct {
	// viewerID is Linear's id for whoever the key belongs to, and viewer
	// their GitHub login: the one match that needs nothing from either side.
	viewerID string
	viewer   string
	// asked is context.json's word on it: a Linear email or name, lower-cased.
	asked map[string]string
	// byID is GitHub's account number to login, for people who connected
	// their GitHub account to Linear.
	byID map[string]string
	// byName is a name as its words (see nameWords), for when nothing else
	// matches: a person's name as GitHub has it, and any two or more words in
	// a row of their login, so that "Omar Haddad" finds
	// acme-omar-haddad. byRunTogether is a login with its separators
	// taken out, so that "Mia Torres" finds miatorres. In both, what two
	// logins share is there as "", and matches neither.
	byName        map[string]string
	byRunTogether map[string]string
}

// nameWords is a name as its words, in lower case. The dots, underscores
// and dashes of an email address or a login separate words as spaces do, and
// of an address only what is before the @ is read.
func nameWords(name string) []string {
	if at := strings.IndexByte(name, '@'); at > 0 {
		name = name[:at]
	}
	return strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == ' ' || r == '\t' || r == '.' || r == '_' || r == '-'
	})
}

// matchLinear gathers what is known of who is who: the viewer on both
// sides, the people seen on this repository's pull requests, and what
// context.json says.
func matchLinear(viewer ghUser, viewerID string, people map[string]Person, asked map[string]string) linearPeople {
	who := linearPeople{viewerID: viewerID, viewer: viewer.Login, asked: map[string]string{}, byID: map[string]string{},
		byName: map[string]string{}, byRunTogether: map[string]string{}}
	for name, login := range asked {
		if name, login = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(login); name != "" && login != "" {
			who.asked[name] = strings.TrimPrefix(login, "@")
		}
	}
	claim := func(names map[string]string, name, login string) {
		if name == "" {
			return
		}
		if known, ok := names[name]; ok && known != login {
			login = ""
		}
		names[name] = login
	}
	person := func(login, name string) {
		// A login standing in for a name nobody gave is not a name.
		if !strings.EqualFold(name, login) {
			claim(who.byName, strings.Join(nameWords(name), " "), login)
		}
		words := nameWords(login)
		for from := range words {
			for to := from + 2; to <= len(words); to++ {
				claim(who.byName, strings.Join(words[from:to], " "), login)
			}
		}
		claim(who.byRunTogether, strings.Join(words, ""), login)
	}
	for login, known := range people {
		if known.Bot {
			continue
		}
		if known.ID != 0 {
			who.byID[strconv.FormatInt(known.ID, 10)] = login
		}
		person(login, known.Name)
	}
	if viewer.ID != 0 {
		who.byID[strconv.FormatInt(viewer.ID, 10)] = viewer.Login
	}
	person(viewer.Login, viewer.Name)
	return who
}

// login is the user's GitHub login, or "" when nothing says. What
// context.json says comes first, so it can correct any of the rest. Linear
// has an email address for everyone and, for those who gave no name, shows
// it as the name, so the address is read as a name too: priya.nair@ is
// Priya Nair.
func (p linearPeople) login(user linearUser) string {
	for _, name := range []string{user.Email, user.Name, user.DisplayName} {
		if login := p.asked[strings.ToLower(strings.TrimSpace(name))]; login != "" {
			return login
		}
	}
	if user.ID != "" && user.ID == p.viewerID {
		return p.viewer
	}
	if login := p.byID[user.GitHubUserID]; user.GitHubUserID != "" && login != "" {
		return login
	}
	for _, words := range [][]string{nameWords(user.Name), nameWords(user.Email)} {
		named, isNamed := p.byName[strings.Join(words, " ")]
		// One word run together is only a word, and a login may be anyone's.
		together, isTogether := p.byRunTogether[strings.Join(words, "")]
		if len(words) < 2 {
			together, isTogether = "", false
		}
		switch {
		case isNamed && isTogether && named != together:
			// lee-park and leepark both read as Lee Park, so neither is chosen.
		case named != "":
			return named
		case together != "":
			return together
		}
	}
	return ""
}

// linearStages is Linear's type of a workflow state, which is fixed however
// a team names its states, as a stage.
var linearStages = map[string]string{
	"triage": stageTriage, "backlog": stageBacklog, "unstarted": stageTodo,
	"started": stageStarted, "completed": stageDone, "canceled": stageCanceled,
}

var pullURL = regexp.MustCompile(`^https://github\.com/([^/]+/[^/]+)/pull/(\d+)`)

func shapeLinear(node linearIssue, repo Repo, who linearPeople) Issue {
	issue := Issue{
		Source: "linear", Key: node.Identifier, Title: node.Title, URL: node.URL,
		State: node.State.Name, Stage: linearStages[node.State.Type], Priority: int(node.Priority),
		CreatedAt: node.CreatedAt, UpdatedAt: node.UpdatedAt, StartedAt: node.StartedAt,
		ClosedAt: node.CompletedAt, PRs: []int{},
	}
	if issue.ClosedAt == "" {
		issue.ClosedAt = node.CanceledAt
	}
	// A type Linear adds later is read from what the issue's dates say of it.
	if issue.Stage == "" {
		switch {
		case node.CompletedAt != "":
			issue.Stage = stageDone
		case node.CanceledAt != "":
			issue.Stage = stageCanceled
		case node.StartedAt != "":
			issue.Stage = stageStarted
		default:
			issue.Stage = stageBacklog
		}
	}
	if node.Assignee != nil {
		issue.Assignee = who.login(*node.Assignee)
		issue.AssigneeName = node.Assignee.Name
		if issue.AssigneeName == "" {
			issue.AssigneeName = node.Assignee.DisplayName
		}
	}
	for _, attachment := range node.Attachments.Nodes {
		parts := pullURL.FindStringSubmatch(attachment.URL)
		if parts == nil || !strings.EqualFold(parts[1], repo.Slug()) {
			continue
		}
		if number, err := strconv.Atoi(parts[2]); err == nil && !slices.Contains(issue.PRs, number) {
			issue.PRs = append(issue.PRs, number)
		}
	}
	sort.Ints(issue.PRs)
	return issue
}

// linearIssues reads and shapes the issues for a repository. `people` is
// asked for once Linear has answered, so it can hold whoever was seen on
// pull requests in the meantime.
func linearIssues(ctx context.Context, key string, repo Repo, want linearWant, viewer ghUser, people func() map[string]Person, asked map[string]string) ([]Issue, bool, error) {
	nodes, viewerID, more, err := readLinear(ctx, key, want)
	if err != nil {
		return nil, false, err
	}
	who := matchLinear(viewer, viewerID, people(), asked)
	issues := make([]Issue, 0, len(nodes))
	for _, node := range nodes {
		issues = append(issues, shapeLinear(node, repo, who))
	}
	return issues, more, nil
}

const linearRefusedText = "Linear refused the API key. Run `gh hud linear login` to store a new one."

const linearHelp = `Linear is not connected, so the dashboard shows no issues.

To connect it, create a personal API key in Linear's settings, under Security &
access. Read access is all gh hud uses. Then:

  gh hud linear login    store the key in your macOS Keychain
  gh hud linear          say who it signs in as and what a repository would show
  gh hud linear logout   remove the key

On another system, or instead of the Keychain, set ` + linearKeyEnv + `.
`

// runLinear is `gh hud linear`: connect Linear, disconnect it, or say how
// it stands.
func runLinear(ctx context.Context, args []string, repoFlag string) error {
	action := ""
	if len(args) > 0 {
		action = args[0]
	}
	switch action {
	case "login":
		return linearLogin(ctx)
	case "logout":
		return linearLogout(ctx)
	case "":
		return linearStatus(ctx, repoFlag)
	}
	return fmt.Errorf("unknown: linear %s\n\n%s", action, linearHelp)
}

// linearViewer says who a key signs in as, which is also how a key is checked.
func linearViewer(ctx context.Context, key string) (string, error) {
	var data struct {
		Viewer struct {
			Name  string `json:"name"`
			Email string `json:"email"`
		} `json:"viewer"`
		Organization struct {
			Name string `json:"name"`
		} `json:"organization"`
	}
	if err := askLinear(ctx, key, `query { viewer { name email } organization { name } }`, nil, &data); err != nil {
		return "", err
	}
	// Linear shows the address as the name of someone who gave none.
	who := data.Viewer.Email
	if data.Viewer.Name != "" && data.Viewer.Name != data.Viewer.Email {
		who = fmt.Sprintf("%s (%s)", data.Viewer.Name, data.Viewer.Email)
	}
	return fmt.Sprintf("%s in %s", who, data.Organization.Name), nil
}

// linearLogin has `security` ask for the key and store it, so the key is
// never an argument, in the shell's history or on the screen.
func linearLogin(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("on this system gh hud reads the key from the %s environment variable", linearKeyEnv)
	}
	if os.Getenv(linearKeyEnv) != "" {
		fmt.Fprintf(os.Stderr, "%s is set and is used before the Keychain.\n", linearKeyEnv)
	}
	fmt.Fprintln(os.Stderr, "Paste a Linear personal API key, from Linear's settings under Security & access.\nRead access is all gh hud uses. It is stored in your Keychain and only ever sent to Linear.")
	store := exec.CommandContext(ctx, "security", "add-generic-password", "-U", "-s", keychainService, "-a", keychainAccount, "-l", "gh hud: Linear API key", "-w")
	store.Stdin, store.Stdout, store.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := store.Run(); err != nil {
		return fmt.Errorf("the key was not stored: %w", err)
	}
	key, _ := linearKey(ctx)
	who, err := linearViewer(ctx, key)
	if errors.Is(err, errLinearRefused) {
		return errors.New("the key is stored, but Linear refused it. Run `gh hud linear login` again with another")
	}
	if err != nil {
		return fmt.Errorf("the key is stored, but could not be checked: %w", err)
	}
	fmt.Fprintf(os.Stderr, "Linear: signed in as %s. An open dashboard shows issues at its next collection.\n", who)
	return nil
}

func linearLogout(ctx context.Context) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("on this system the key is the %s environment variable: unset it", linearKeyEnv)
	}
	var removed bool
	var failed error
	for _, service := range []string{keychainService, oldKeychainService} {
		if _, err := run(ctx, "", "security", "delete-generic-password", "-s", service, "-a", keychainAccount); err == nil {
			removed = true
		} else if failed == nil {
			failed = err
		}
	}
	if !removed {
		if key, _ := linearKey(ctx); key == "" {
			fmt.Fprintln(os.Stderr, "No Linear key was stored.")
			return nil
		}
		return fmt.Errorf("the key was not removed: %w", failed)
	}
	fmt.Fprintln(os.Stderr, "Removed the Linear key from your Keychain.")
	if os.Getenv(linearKeyEnv) != "" {
		fmt.Fprintf(os.Stderr, "%s is still set, and gh hud uses it.\n", linearKeyEnv)
	}
	return nil
}

// linearStatus says whether Linear is connected and, for a repository with
// a snapshot, what its page would show and who could not be matched.
func linearStatus(ctx context.Context, repoFlag string) error {
	key, from := linearKey(ctx)
	if key == "" {
		fmt.Fprint(os.Stderr, linearHelp)
		return nil
	}
	who, err := linearViewer(ctx, key)
	if errors.Is(err, errLinearRefused) {
		return errors.New(linearRefusedText)
	}
	if err != nil {
		return err
	}
	fmt.Printf("Linear: signed in as %s, with the key from %s.\n", who, from)

	repo, err := resolveRepo(ctx, repoFlag, true)
	if err != nil {
		fmt.Println("Run this in a clone, or with --repo owner/name, to see what a repository would show.")
		return nil
	}
	store := storeOf(repo)
	snapshot, _ := store.viewersSnapshot(ctx)
	if snapshot == nil {
		fmt.Printf("%s has not been collected yet: run `gh hud sync --repo %s` first.\n", repo.Slug(), repo.Slug())
		return nil
	}
	settings := store.settings().Linear
	want := wantFromLinear(settings, snapshot.OpenPRs, snapshot.MergedPRs, time.Now().UTC())
	if len(want.teams) == 0 {
		fmt.Printf("%s: no Linear team to ask about. Its pull requests name no issue keys such as ENG-1234; name the teams as linear.teams in context.json.\n", repo.Slug())
		return nil
	}
	viewer, err := whoAmI(ctx)
	if err != nil {
		return err
	}
	issues, more, err := linearIssues(ctx, key, repo, want, viewer, func() map[string]Person { return snapshot.People }, settings.People)
	if err != nil {
		return err
	}
	active, yours, linked := 0, 0, 0
	unmatched := map[string]bool{}
	for _, issue := range issues {
		if issue.Stage == stageStarted || issue.Stage == stageTodo {
			active++
			if issue.Assignee == viewer.Login {
				yours++
			}
			if issue.Assignee == "" && issue.AssigneeName != "" {
				unmatched[issue.AssigneeName] = true
			}
		}
		if len(issue.PRs) > 0 {
			linked++
		}
	}
	teams, source, read := "teams", "named by its pull requests", "issues read"
	if len(want.teams) == 1 {
		teams = "team"
	}
	if len(settings.teams()) > 0 {
		source = "from context.json"
	}
	if more {
		read += " (Linear has more)"
	}
	fmt.Printf("%s: %s %s, %s.\n", repo.Slug(), teams, strings.Join(want.teams, ", "), source)
	fmt.Printf("  %d %s: %d in progress or to do, %d of them yours, and %d that Linear links to a pull request here.\n",
		len(issues), read, active, yours, linked)
	if len(unmatched) > 0 {
		fmt.Printf("  Not matched to a GitHub login: %s.\n  To match them, add each to context.json as \"linear\": {\"people\": {\"Their Name\": \"their-login\"}}.\n", strings.Join(sortedKeys(unmatched), ", "))
	}
	return nil
}
