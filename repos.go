package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// The repository menu offers the repositories the viewer has opened before
// and those where pull requests wait on them, so the next one to look at is
// usually a click away. Its counts are the view of all repositories' own, so
// the menu and the home page never disagree about what needs the viewer.

const (
	// authoredDays is how recently one of the viewer's open pull requests must
	// have changed to count: older ones are not what they are working on.
	authoredDays = 90
	// countsKept is how old the view's pull requests may be before opening the
	// menu collects them again.
	countsKept = 5 * time.Minute
	// countsRetry is how long after the view's collection fails the menu asks
	// for another. Without it a collection that fails would be asked for, and
	// fail, at every opening of the menu.
	countsRetry = time.Minute
	// countsPoll is how often the very first request for the menu looks
	// whether the view's pull requests have landed.
	countsPoll = 100 * time.Millisecond
)

type listedRepo struct {
	Repo   string `json:"repo"`
	Opened bool   `json:"opened"`
	// OpenedAt is when the repository's snapshot was last saved.
	OpenedAt string `json:"openedAt,omitempty"`
	// Authored are the viewer's open pull requests changed in the last
	// authoredDays, and ReviewRequested those waiting on their review by name.
	Authored        int `json:"authored"`
	ReviewRequested int `json:"reviewRequested"`
	at              time.Time
}

type repoListView struct {
	Viewer string       `json:"viewer"`
	Repos  []listedRepo `json:"repos"`
	// CountsAsOf is when the pull requests were counted, empty when they
	// could not be: the list is then only the repositories opened before.
	CountsAsOf string `json:"countsAsOf"`
}

// repoList is every repository with a snapshot on disk, most recently saved
// first, then every other one where pull requests wait on the viewer. When
// the view's pull requests are missing or older than countsKept, it starts a
// collection of the view, the same one the home page starts, and answers with
// what there is. Only when there are none yet, as just after gh hud starts,
// does it wait for them to land or the collection to end. It does not count
// as a page showing the view: the view collects again on its timer only while
// one does.
func (s *server) repoList(process, request context.Context) repoListView {
	view := s.view(process)
	snapshot, _ := viewersAll(request)
	if !prsFresh(snapshot) && !view.failedWithin(countsRetry) {
		view.sync(process)
	}
	for (snapshot == nil || snapshot.PRsAsOf == "") && view.isSyncing() && request.Err() == nil {
		select {
		case <-request.Done():
		case <-time.After(countsPoll):
		}
		snapshot, _ = viewersAll(request)
	}

	opened, viewer := openedRepos()
	// Without the view's snapshot the viewer is the account gh signs in with,
	// or, when gh cannot say, the one the newest snapshot on disk was made for.
	if me, err := whoAmI(request); err == nil {
		viewer = me.Login
	}
	// GitHub matches names without regard to case, and so does the list.
	entries := map[string]*listedRepo{}
	for i := range opened {
		entries[strings.ToLower(opened[i].Repo)] = &opened[i]
	}
	if snapshot != nil {
		viewer = snapshot.Viewer.Login
		for _, pr := range snapshot.PRs {
			key := strings.ToLower(pr.Repo)
			if entries[key] == nil {
				entries[key] = &listedRepo{Repo: pr.Repo}
			}
			// The view's own pull requests are the viewer's changed in the
			// last authoredDays, and "you" those asked of them by name, not
			// drafts, as the menu has always counted them.
			switch pr.Asked {
			case "":
				entries[key].Authored++
			case "you":
				entries[key].ReviewRequested++
			}
		}
	}

	list := repoListView{Viewer: viewer, Repos: []listedRepo{}}
	if snapshot != nil {
		list.CountsAsOf = snapshot.PRsAsOf
	}
	for _, listed := range entries {
		// A repository where only a team's review is asked is on the home page,
		// not in the menu, which never listed those.
		if listed.Opened || listed.Authored+listed.ReviewRequested > 0 {
			list.Repos = append(list.Repos, *listed)
		}
	}
	sort.Slice(list.Repos, func(i, j int) bool {
		a, b := list.Repos[i], list.Repos[j]
		switch {
		case a.Opened != b.Opened:
			return a.Opened
		case a.Opened:
			return a.at.After(b.at)
		case a.ReviewRequested != b.ReviewRequested:
			return a.ReviewRequested > b.ReviewRequested
		case a.Authored != b.Authored:
			return a.Authored > b.Authored
		}
		return strings.ToLower(a.Repo) < strings.ToLower(b.Repo)
	})
	return list
}

// prsFresh says the view's pull requests are there and younger than countsKept.
func prsFresh(snapshot *AllSnapshot) bool {
	if snapshot == nil {
		return false
	}
	at, err := time.Parse(time.RFC3339, snapshot.PRsAsOf)
	return err == nil && time.Since(at) < countsKept
}

// openedRepos are the repositories with a snapshot on disk. Their folders
// are named in lower case, so the spelling comes from the snapshot. So does
// the viewer, from the newest of them, for when GitHub cannot be asked.
func openedRepos() ([]listedRepo, string) {
	var (
		opened   []listedRepo
		viewer   string
		viewedAt time.Time
	)
	owners, _ := os.ReadDir(rootDir())
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		names, _ := os.ReadDir(filepath.Join(rootDir(), owner.Name()))
		for _, name := range names {
			path := filepath.Join(rootDir(), owner.Name(), name.Name(), "data.json")
			info, err := os.Stat(path)
			if !name.IsDir() || err != nil {
				continue
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var snapshot struct {
				Repo   string `json:"repo"`
				Viewer Viewer `json:"viewer"`
			}
			if json.Unmarshal(raw, &snapshot) != nil || snapshot.Repo == "" {
				continue
			}
			at := info.ModTime()
			if at.After(viewedAt) {
				viewer, viewedAt = snapshot.Viewer.Login, at
			}
			opened = append(opened, listedRepo{Repo: snapshot.Repo, Opened: true, OpenedAt: at.UTC().Format(time.RFC3339), at: at})
		}
	}
	return opened, viewer
}
