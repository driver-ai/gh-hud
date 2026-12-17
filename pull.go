package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A pull request has a page of its own, at /owner/name/pull/123/. It shows
// the description beside what the diff is made of, and can hold a
// walkthrough: scenes an agent writes as data and the page draws (see
// walkthrough.go). Everything here is the computed half: the pull request as
// GitHub gives it, its diff read into files and hunks, and what kind of file
// each one is.

// pullHunk is one stretch of a file's diff. A line is its sign ("+", "-" or
// " ") and its text.
type pullHunk struct {
	Header string      `json:"header"`
	Lines  [][2]string `json:"lines"`
}

type pullFile struct {
	Path string `json:"path"`
	// From is the path it was renamed from.
	From      string `json:"from,omitempty"`
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Binary    bool   `json:"binary,omitempty"`
	// Cases are the names of the tests a test file adds, in its own words.
	Cases []string   `json:"cases,omitempty"`
	Hunks []pullHunk `json:"hunks"`
}

// Pull is the file the pull request's page reads. Viewer is the account it
// was read for: after `gh auth switch` it is fetched again.
type Pull struct {
	Repo         string `json:"repo"`
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Author       string `json:"author"`
	AuthorName   string `json:"authorName"`
	Body         string `json:"body"`
	Base         string `json:"base"`
	Head         string `json:"head"`
	HeadSHA      string `json:"headSha"`
	State        string `json:"state"`
	IsDraft      bool   `json:"isDraft"`
	Commits      int    `json:"commits"`
	Additions    int    `json:"additions"`
	Deletions    int    `json:"deletions"`
	ChangedFiles int    `json:"changedFiles"`
	URL          string `json:"url"`
	// Asked says the viewer's review is requested.
	Asked     bool       `json:"asked"`
	Viewer    string     `json:"viewer"`
	FetchedAt string     `json:"fetchedAt"`
	Files     []pullFile `json:"files"`
}

// pullFresh is how long an open pull request's saved copy is shown before
// GitHub is asked whether it has moved. One that is merged or closed no
// longer changes.
const pullFresh = 2 * time.Minute

// pullStore is the folder of one pull request inside its repository's.
func (s *Store) pullStore(number int) (*Store, error) {
	store := &Store{dir: filepath.Join(s.dir, "pulls", itoa(number))}
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		return nil, err
	}
	return store, nil
}

func (s *Store) savedPull() *Pull {
	var pull Pull
	if json.Unmarshal(s.read("pull.json", ""), &pull) != nil || pull.Number == 0 {
		return nil
	}
	return &pull
}

type ghPull struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Author struct {
		Login string `json:"login"`
		Name  string `json:"name"`
	} `json:"author"`
	Body         string            `json:"body"`
	Base         string            `json:"baseRefName"`
	Head         string            `json:"headRefName"`
	BaseSHA      string            `json:"baseRefOid"`
	HeadSHA      string            `json:"headRefOid"`
	State        string            `json:"state"`
	IsDraft      bool              `json:"isDraft"`
	Commits      []json.RawMessage `json:"commits"`
	Additions    int               `json:"additions"`
	Deletions    int               `json:"deletions"`
	ChangedFiles int               `json:"changedFiles"`
	URL          string            `json:"url"`
	Requests     []struct {
		Login string `json:"login"`
	} `json:"reviewRequests"`
}

const ghPullFields = "number,title,author,body,baseRefName,baseRefOid,headRefName,headRefOid,state,isDraft,commits,additions,deletions,changedFiles,url,reviewRequests"

// loadPull is the pull request with its diff, from the copy in store when
// that is recent enough and from GitHub otherwise. The diff is only fetched
// again when the head commit has moved, since it is the slow half.
func loadPull(ctx context.Context, repo Repo, store *Store, number int) (*Pull, error) {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil, err
	}
	saved := store.savedPull()
	if saved != nil && saved.Viewer != viewer.Login {
		saved = nil
	}
	if saved != nil {
		at, err := time.Parse(time.RFC3339, saved.FetchedAt)
		if saved.State != "OPEN" || (err == nil && time.Since(at) < pullFresh) {
			return saved, nil
		}
	}

	var view ghPull
	if err := ghJSON(ctx, &view, "pr", "view", itoa(number), "--repo", repo.Slug(), "--json", ghPullFields); err != nil {
		return nil, err
	}
	pull := &Pull{
		Repo: repo.Slug(), Number: view.Number, Title: view.Title, Author: view.Author.Login, AuthorName: view.Author.Name,
		Body: view.Body, Base: view.Base, Head: view.Head, HeadSHA: view.HeadSHA, State: view.State, IsDraft: view.IsDraft,
		Commits: len(view.Commits), Additions: view.Additions, Deletions: view.Deletions, ChangedFiles: view.ChangedFiles, URL: view.URL,
		Viewer: viewer.Login, FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}
	for _, request := range view.Requests {
		pull.Asked = pull.Asked || request.Login == viewer.Login
	}
	if saved != nil && saved.HeadSHA == pull.HeadSHA {
		pull.Files = saved.Files
	} else {
		raw, err := run(ctx, "", "gh", "pr", "diff", itoa(number), "--repo", repo.Slug())
		if err != nil {
			if !tooLarge(err) {
				return nil, err
			}
			// Too large for GitHub to diff, so git does it.
			from, err := mergeBase(ctx, repo, view.BaseSHA, view.HeadSHA)
			if err != nil {
				return nil, fmt.Errorf("this pull request is too large for GitHub to diff, and its starting commit could not be found: %w", err)
			}
			diff, err := gitDiff(ctx, repo.URL, store.dir, from, view.HeadSHA)
			if err != nil {
				return nil, fmt.Errorf("this pull request is too large for GitHub to diff, and git could not diff it either: %w", err)
			}
			raw = []byte(diff)
		}
		pull.Files = parseDiff(string(raw))
	}
	raw, err := json.Marshal(pull)
	if err != nil {
		return nil, err
	}
	return pull, store.write("pull.json", raw)
}

var hunkHeader = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)

// parseDiff reads a unified diff, as `gh pr diff` prints it, into files and
// hunks. A hunk's header says how many lines it holds on each side, and the
// hunk is read by that count: a removed line of text "-- a/file" would
// otherwise look like the start of the next file.
func parseDiff(diff string) []pullFile {
	files := []pullFile{}
	var file *pullFile
	var hunk *pullHunk
	old, fresh := 0, 0
	end := func() {
		if file == nil {
			return
		}
		if file.Path == "" {
			file.Path = file.From
		}
		file.Kind = fileKind(file.Path)
		if file.Kind == "test" {
			file.Cases = testCases(file)
		}
		if file.Hunks == nil {
			file.Hunks = []pullHunk{}
		}
		files = append(files, *file)
		file, hunk = nil, nil
	}
	for _, line := range strings.Split(diff, "\n") {
		if hunk != nil && (old > 0 || fresh > 0) {
			sign, text := " ", ""
			if line != "" {
				sign, text = line[:1], line[1:]
			}
			switch sign {
			case "+":
				fresh--
				file.Additions++
			case "-":
				old--
				file.Deletions++
			case `\`:
				// "\ No newline at end of file" is about the line before it.
				continue
			default:
				sign = " "
				old--
				fresh--
			}
			hunk.Lines = append(hunk.Lines, [2]string{sign, strings.TrimSuffix(text, "\r")})
			continue
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			end()
			file = &pullFile{Status: "modified"}
			// Both names are the same unless it is a rename, which says so below.
			if names := strings.TrimPrefix(line, "diff --git "); len(names)%2 == 1 {
				half := names[:len(names)/2]
				if strings.HasPrefix(half, "a/") && names[len(names)/2+1:] == "b/"+half[2:] {
					file.Path = half[2:]
				}
			}
		case file == nil:
		case strings.HasPrefix(line, "new file mode"):
			file.Status = "added"
		case strings.HasPrefix(line, "deleted file mode"):
			file.Status = "removed"
		case strings.HasPrefix(line, "rename from "):
			file.Status, file.From = "renamed", diffPath(strings.TrimPrefix(line, "rename from "))
		case strings.HasPrefix(line, "rename to "):
			file.Path = diffPath(strings.TrimPrefix(line, "rename to "))
		case strings.HasPrefix(line, "Binary files ") || strings.HasPrefix(line, "GIT binary patch"):
			file.Binary = true
		case strings.HasPrefix(line, "--- "):
			if name := diffPath(strings.TrimPrefix(line, "--- ")); strings.HasPrefix(name, "a/") && file.Path == "" {
				file.Path = name[2:]
			}
		case strings.HasPrefix(line, "+++ "):
			if name := diffPath(strings.TrimPrefix(line, "+++ ")); strings.HasPrefix(name, "b/") {
				file.Path = name[2:]
			}
		case strings.HasPrefix(line, "@@ "):
			counts := hunkHeader.FindStringSubmatch(line)
			if counts == nil {
				continue
			}
			old, fresh = 1, 1
			if counts[1] != "" {
				old, _ = strconv.Atoi(counts[1])
			}
			if counts[2] != "" {
				fresh, _ = strconv.Atoi(counts[2])
			}
			file.Hunks = append(file.Hunks, pullHunk{Header: line, Lines: [][2]string{}})
			hunk = &file.Hunks[len(file.Hunks)-1]
		}
	}
	end()
	return files
}

// diffPath is a path as a diff writes it: in quotes, with escapes, when it
// holds a space or a character outside ASCII.
func diffPath(name string) string {
	name = strings.TrimSuffix(name, "\t")
	if strings.HasPrefix(name, `"`) {
		if plain, err := strconv.Unquote(name); err == nil {
			return plain
		}
	}
	return name
}

var (
	isTestDir     = regexp.MustCompile(`(^|/)(tests?|__tests__|specs?|e2e|cypress|playwright)/`)
	isTestName    = regexp.MustCompile(`(\.(test|spec)\.[a-z]+|_test\.(go|py|rb|exs?)|_spec\.rb|Tests?\.(java|kt|cs|swift))$|(^|/)test_[^/]*\.py$`)
	isFixtureDir  = regexp.MustCompile(`(^|/)(fixtures?|__fixtures__|__snapshots__|__mocks__|testdata|test-utils|test_utils|testutils|mocks|cassettes)/`)
	isFixtureName = regexp.MustCompile(`\.snap$|(^|/)(conftest\.py|setupTests\.[a-z]+|[a-z]+\.setup\.[a-z]+)$`)
	isGenerated   = regexp.MustCompile(`(^|/)(package-lock\.json|yarn\.lock|pnpm-lock\.yaml|bun\.lockb?|go\.sum|Cargo\.lock|poetry\.lock|uv\.lock|Gemfile\.lock|composer\.lock)$|\.min\.(js|css)$|\.(pb|gen|generated)\.[a-z]+$|(^|/)(dist|build|vendor|node_modules)/`)
	isMigration   = regexp.MustCompile(`(^|/)(migrations?|alembic|migrate)/`)
	isDocName     = regexp.MustCompile(`\.(md|mdx|rst|txt|adoc)$|(^|/)(LICENSE|NOTICE|CHANGELOG)[^/]*$`)
	isConfigName  = regexp.MustCompile(`(^|/)(\.[^/]+|Makefile|Dockerfile[^/]*|[^/]+\.config\.[a-z]+|tsconfig[^/]*\.json|package\.json|pyproject\.toml|setup\.(py|cfg)|requirements[^/]*\.txt|go\.mod|Cargo\.toml|Gemfile)$|^\.github/|\.(ya?ml|toml|ini|cfg|env)$`)
)

// fileKind says what a changed file is, from its path alone: test, fixture
// (what tests stand on), generated, migration, docs, config, or source for
// everything else. The page counts by it, and a walkthrough has no scenes
// about tests.
func fileKind(name string) string {
	switch {
	case isGenerated.MatchString(name):
		return "generated"
	case isFixtureDir.MatchString(name) || isFixtureName.MatchString(name):
		return "fixture"
	case isTestName.MatchString(name) || isTestDir.MatchString(name):
		return "test"
	case isMigration.MatchString(name):
		return "migration"
	case isDocName.MatchString(name):
		return "docs"
	case isConfigName.MatchString(name):
		return "config"
	}
	return "source"
}

var caseNames = []*regexp.Regexp{
	regexp.MustCompile(`^\s*(?:it|test)(?:\.each\([^)]*\))?\(\s*'((?:[^'\\]|\\.)+)'`),
	regexp.MustCompile(`^\s*(?:it|test)(?:\.each\([^)]*\))?\(\s*"((?:[^"\\]|\\.)+)"`),
	regexp.MustCompile("^\\s*(?:it|test)(?:\\.each\\([^)]*\\))?\\(\\s*`([^`]+)`"),
	regexp.MustCompile(`^\s*(?:async )?def test_(\w+)`),
	regexp.MustCompile(`^func Test(\w+)\(`),
	regexp.MustCompile(`^\s*(?:it|scenario|specify) ['"](.+?)['"]`),
}

// testCases are the tests a file adds, each by the name its author gave it.
func testCases(file *pullFile) []string {
	cases := []string{}
	for _, hunk := range file.Hunks {
		for _, line := range hunk.Lines {
			if line[0] != "+" {
				continue
			}
			for index, pattern := range caseNames {
				if found := pattern.FindStringSubmatch(line[1]); found != nil {
					name := found[1]
					if index == 3 {
						name = strings.ReplaceAll(name, "_", " ")
					}
					cases = append(cases, name)
					break
				}
			}
		}
	}
	return cases
}

// diffText is the diff as the agent reads it: a line of equals signs starts
// a file, a line of hyphens starts a hunk.
func diffText(files []pullFile) string {
	var out strings.Builder
	for _, file := range files {
		writeFileDiff(&out, file)
	}
	return out.String()
}

func writeFileDiff(out *strings.Builder, file pullFile) {
	fmt.Fprintf(out, "======== FILE %s (%s)\n", file.Path, file.Status)
	if file.Binary {
		out.WriteString("(binary file, not shown)\n")
	}
	for _, hunk := range file.Hunks {
		fmt.Fprintf(out, "-------- HUNK %s\n", hunk.Header)
		for _, line := range hunk.Lines {
			out.WriteString(line[0])
			out.WriteString(line[1])
			out.WriteByte('\n')
		}
	}
}
