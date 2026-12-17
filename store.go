package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

type Repo struct {
	Owner    string
	Name     string
	Branches Branches
	// URL is the repository's https address on whichever host it lives,
	// which its history is fetched from.
	URL string
}

func (r Repo) Slug() string { return r.Owner + "/" + r.Name }

type repoView struct {
	NameWithOwner    string `json:"nameWithOwner"`
	URL              string `json:"url"`
	DefaultBranchRef struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
}

const repoFields = "nameWithOwner,url,defaultBranchRef"

// errNoRepo is resolveRepo's answer when nothing says which repository to
// show. The dashboard starts anyway, on the view of all repositories.
var errNoRepo = errors.New("not inside a GitHub repository: run this from a clone, or pass --repo owner/name")

// errNoSuchRepo is lookupRepo's answer when GitHub has no repository by that
// name that the viewer can see. GitHub does not say which of the two it is.
var errNoSuchRepo = errors.New("no such repository on GitHub, or you cannot see it")

// resolveRepo works out which repository to show. With no flag it is the
// repository of the current directory; failing that, when followLast is set,
// the last one shown.
func resolveRepo(ctx context.Context, flag string, followLast bool) (Repo, error) {
	var here repoView
	hereErr := ghJSON(ctx, &here, "repo", "view", "--json", repoFields)
	if hereErr != nil {
		here = repoView{}
	}

	switch {
	case flag != "" && !strings.EqualFold(flag, here.NameWithOwner):
		return lookupRepo(ctx, flag)
	case flag == "" && here.NameWithOwner == "" && !followLast:
		return Repo{}, errNoRepo
	case flag == "" && here.NameWithOwner == "":
		migrateLast()
		last, err := os.ReadFile(filepath.Join(rootDir(), lastFile))
		if err != nil {
			return Repo{}, errNoRepo
		}
		return lookupRepo(ctx, strings.TrimSpace(string(last)))
	}
	return repoFrom(ctx, here)
}

// lookupRepo is the repository by that name. Unlike resolveRepo it asks
// GitHub about nothing else, such as the folder gh hud runs in.
func lookupRepo(ctx context.Context, slug string) (Repo, error) {
	var view repoView
	if err := ghJSON(ctx, &view, "repo", "view", slug, "--json", repoFields); err != nil {
		if strings.Contains(err.Error(), "Could not resolve to a Repository") {
			return Repo{}, fmt.Errorf("%s: %w", slug, errNoSuchRepo)
		}
		return Repo{}, err
	}
	return repoFrom(ctx, view)
}

// repoFrom completes what GitHub said about a repository with its release
// branch, which takes asking again.
func repoFrom(ctx context.Context, view repoView) (Repo, error) {
	owner, name, ok := strings.Cut(view.NameWithOwner, "/")
	if !ok {
		return Repo{}, fmt.Errorf("unexpected repository name %q", view.NameWithOwner)
	}
	repo := Repo{Owner: owner, Name: name, Branches: Branches{Default: view.DefaultBranchRef.Name}, URL: view.URL}
	repo.Branches.Release = releaseBranch(ctx, repo)
	return repo, nil
}

// releaseNames are the branches gh hud takes for a release branch.
var releaseNames = []string{"main", "master"}

// Some teams land work on one branch and release by merging it into `main`
// or `master`. When the default branch is neither and one of them exists,
// that is the release branch. Otherwise the repository has none.
func releaseBranch(ctx context.Context, repo Repo) string {
	if slices.Contains(releaseNames, repo.Branches.Default) {
		return ""
	}
	for _, candidate := range releaseNames {
		var branch struct {
			Name string `json:"name"`
		}
		if err := ghJSON(ctx, &branch, "api", "repos/"+repo.Slug()+"/branches/"+candidate); err == nil && branch.Name == candidate {
			return candidate
		}
	}
	return ""
}

// rootName is the folder everything is kept in. oldRootName is what it was
// called while this was gh pulse.
const (
	rootName    = "gh-hud"
	oldRootName = "gh-pulse"
)

var adoptRoot sync.Once

func rootDir() string {
	base, err := os.UserConfigDir()
	if err != nil {
		base = os.TempDir()
	}
	dir := filepath.Join(base, rootName)
	adoptRoot.Do(func() { adoptOldRoot(filepath.Join(base, oldRootName), dir) })
	return dir
}

// adoptOldRoot gives gh pulse's folder its new name, so that snapshots,
// briefings and marks made before the rename are still there. A folder
// already under the new name is the one in use, and the old one is left alone.
func adoptOldRoot(old, dir string) {
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return
	}
	if info, err := os.Stat(old); err != nil || !info.IsDir() {
		return
	}
	_ = os.Rename(old, dir)
}

// Store is the folder holding one repository's snapshot, briefing and triage
// state. The dashboard and the MCP server are separate processes that meet here.
type Store struct{ dir string }

func openStore(repo Repo) (*Store, error) {
	// The repositories of an owner called last need the old file's name.
	migrateLast()
	store := storeOf(repo)
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		return nil, err
	}
	return store, nil
}

// storeOf is the repository's folder, whether or not it has been made.
func storeOf(repo Repo) *Store {
	return &Store{dir: filepath.Join(rootDir(), strings.ToLower(repo.Owner), strings.ToLower(repo.Name))}
}

// remember makes repo the last one shown, which gh hud falls back to outside
// a clone and the MCP server follows. Only the viewer choosing a repository
// does this: a command run for it, or a dashboard opened. Opening a folder for
// any other reason, such as a collection on a timer or the MCP server reading
// one, must not move the MCP server off what the viewer last chose.
//
// It is replaced in one step, as a store's files are, so the MCP server never
// reads it empty and two dashboards opened at once never mix their names.
func remember(repo Repo) error {
	migrateLast()
	root := &Store{dir: rootDir()}
	return root.write(lastFile, []byte(repo.Slug()+"\n"))
}

// lastFile names the repository shown last. It is beside the owners' folders,
// so it has a dot in its name, as no login has.
const lastFile = "last.txt"

// migrateLast moves the file that named the repository shown last before it
// had a dot in its name, "last", which is also the folder of an owner called
// last. A last.txt already there is newer, and the old file is dropped.
func migrateLast() {
	old := filepath.Join(rootDir(), "last")
	if info, err := os.Lstat(old); err != nil || !info.Mode().IsRegular() {
		return
	}
	if _, err := os.Stat(filepath.Join(rootDir(), lastFile)); err == nil {
		_ = os.Remove(old)
		return
	}
	_ = os.Rename(old, filepath.Join(rootDir(), lastFile))
}

func (s *Store) path(name string) string { return filepath.Join(s.dir, name) }

// briefingAt is when the agent last saved a briefing, or "" if it never has.
func (s *Store) briefingAt() string {
	var briefing struct {
		WrittenAt string `json:"writtenAt"`
	}
	_ = json.Unmarshal(s.read("briefing.json", "{}"), &briefing)
	return briefing.WrittenAt
}

// viewersBriefing is the repository's briefing, and when it was written, if
// it was written for the account gh signs in with now, and "{}" otherwise. A
// briefing saved before briefings named their account is taken to be the
// account's whose snapshot is there, so it is shown only beside that one.
func (s *Store) viewersBriefing(ctx context.Context) ([]byte, string) {
	raw := s.read("briefing.json", "")
	var briefing struct {
		WrittenAt string `json:"writtenAt"`
		Viewer    string `json:"viewer"`
	}
	if json.Unmarshal(raw, &briefing) != nil {
		return []byte("{}"), ""
	}
	viewer := briefing.Viewer
	if viewer == "" {
		head, ok := readHead(s.path("data.json"))
		if !ok {
			return []byte("{}"), ""
		}
		viewer = head.Viewer.Login
	}
	if !isViewer(ctx, viewer) {
		return []byte("{}"), ""
	}
	return raw, briefing.WrittenAt
}

// snapshotHead is what a page's status needs from a snapshot, the
// repository's or the view's: when it was collected, its revision and for
// whom. headCache keeps it by file, with the size and time of the file it was
// read from, so a status that finds them unchanged need not read a snapshot
// that runs to hundreds of kilobytes, as it otherwise would every second
// while a collection lands. A file written since, by this process or another
// such as gh hud sync, has another size or time and is read again.
type snapshotHead struct {
	GeneratedAt string `json:"generatedAt"`
	Revision    int    `json:"revision"`
	Viewer      Viewer `json:"viewer"`
	size        int64
	modTime     time.Time
}

var headCache = struct {
	sync.Mutex
	heads map[string]snapshotHead
}{heads: map[string]snapshotHead{}}

// readHead is the head of the snapshot at path, or false when there is none.
func readHead(path string) (snapshotHead, bool) {
	info, err := os.Stat(path)
	headCache.Lock()
	defer headCache.Unlock()
	if err != nil {
		delete(headCache.heads, path)
		return snapshotHead{}, false
	}
	if head, ok := headCache.heads[path]; ok && head.size == info.Size() && head.modTime.Equal(info.ModTime()) {
		return head, true
	}
	raw, err := os.ReadFile(path)
	var head snapshotHead
	if err != nil || json.Unmarshal(raw, &head) != nil {
		return snapshotHead{}, false
	}
	// The file read may be newer than the one looked at: then the next look
	// finds another size or time and reads it again.
	head.size, head.modTime = info.Size(), info.ModTime()
	headCache.heads[path] = head
	return head, true
}

// read returns the file, or `fallback` when it has not been written yet.
func (s *Store) read(name string, fallback string) []byte {
	raw, err := os.ReadFile(s.path(name))
	if err != nil {
		return []byte(fallback)
	}
	return raw
}

// write replaces the file in one step, so a reader in the other process never
// sees half of it.
func (s *Store) write(name string, raw []byte) error {
	temp, err := os.CreateTemp(s.dir, name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(temp.Name(), s.path(name))
}

func (s *Store) snapshot() *Snapshot {
	snapshot, _ := s.readSnapshot()
	return snapshot
}

func (s *Store) readSnapshot() (*Snapshot, []byte) {
	raw, err := os.ReadFile(s.path("data.json"))
	if err != nil {
		return nil, nil
	}
	var snapshot Snapshot
	if json.Unmarshal(raw, &snapshot) != nil {
		return nil, nil
	}
	return &snapshot, raw
}

// viewersSnapshot is the repository's snapshot, and the file it was read
// from, when it was made for the account gh signs in with now. After `gh auth
// switch` the one saved is another account's, with its notifications and its
// "yours", and is not shown until one collected for this account replaces it.
func (s *Store) viewersSnapshot(ctx context.Context) (*Snapshot, []byte) {
	snapshot, raw := s.readSnapshot()
	if snapshot == nil || !isViewer(ctx, snapshot.Viewer.Login) {
		return nil, nil
	}
	return snapshot, raw
}

// Settings is the part of context.json, the file the viewer writes by hand,
// that decides what is collected. The page reads the rest of that file itself.
type Settings struct {
	// DependabotManifests are the manifests, such as
	// "frontend/package-lock.json", whose open Dependabot alerts the viewer
	// wants to see. With none, alerts are not collected.
	DependabotManifests []string `json:"dependabotManifests"`
	// CommitEmails are addresses besides the ones gh hud already knows that
	// the viewer commits under, for repositories where git is set to another.
	CommitEmails []string `json:"commitEmails"`
	// Linear says which Linear teams to show and who is who there. It only
	// matters once a Linear API key is set up (see linear.go).
	Linear LinearSettings `json:"linear"`
}

// manifests is the watched manifests, trimmed, without repeats and in order,
// so two readings of the same list compare equal.
func (s Settings) manifests() []string {
	var paths []string
	for _, path := range s.DependabotManifests {
		if path = strings.Trim(strings.TrimSpace(path), "/"); path != "" {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return slices.Compact(paths)
}

// commitEmails is the viewer's extra addresses, trimmed and lower-cased as
// commits are matched, without blanks or repeats, so two readings of the same
// list compare equal.
func (s Settings) commitEmails() []string {
	var emails []string
	for _, email := range s.CommitEmails {
		if email = strings.ToLower(strings.TrimSpace(email)); email != "" {
			emails = append(emails, email)
		}
	}
	sort.Strings(emails)
	return slices.Compact(emails)
}

// settings reads context.json. A file that is missing or does not parse
// asks for nothing.
func (s *Store) settings() Settings {
	var settings Settings
	_ = json.Unmarshal(s.read("context.json", "{}"), &settings)
	return settings
}

func (s *Store) saveSnapshot(snapshot *Snapshot) error {
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	return s.write("data.json", raw)
}

// syncNow collects a fresh snapshot, saving it each time a part of it lands.
func syncNow(ctx context.Context, repo Repo, store *Store, wait historyWait, progress func(string)) (*Snapshot, error) {
	return collect(ctx, repo, store.snapshot(), store.settings(), store.history(repo), wait, progress, store.saveSnapshot)
}
