package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// listedWalk is one saved walkthrough as the dashboard lists it: enough to
// name its pull request, open it, and say how it stands. Those shared by
// teammates are not here: they are only looked for when a pull request's
// page is opened (see share.go).
type listedWalk struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	// State is how the pull request stood when its page was last open:
	// OPEN, MERGED or CLOSED.
	State     string `json:"state"`
	WrittenAt string `json:"writtenAt"`
	HeadSHA   string `json:"headSha"`
	Scenes    int    `json:"scenes"`
	Asks      int    `json:"asks"`
	// Moved says the pull request's page has seen a later head commit. The
	// dashboard's own collection may know of one as well.
	Moved  bool `json:"moved"`
	viewer string
}

// walkCache keeps what was read of each pull request's folder, with the
// sizes and times of its files, since the page's status asks every few
// seconds and a pull request's diff can run to a megabyte.
var walkCache = struct {
	sync.Mutex
	read map[string]cachedWalk
}{read: map[string]cachedWalk{}}

type cachedWalk struct {
	walkSize, pullSize int64
	walkTime, pullTime time.Time
	walk               listedWalk
}

// listedWalk is the walkthrough in a pull request's folder, or false when
// there is none.
func (s *Store) listedWalk() (listedWalk, bool) {
	walkInfo, err := os.Stat(s.path("walkthrough.json"))
	if err != nil {
		return listedWalk{}, false
	}
	pullInfo, err := os.Stat(s.path("pull.json"))
	if err != nil {
		return listedWalk{}, false
	}
	found := cachedWalk{walkSize: walkInfo.Size(), walkTime: walkInfo.ModTime(), pullSize: pullInfo.Size(), pullTime: pullInfo.ModTime()}
	walkCache.Lock()
	defer walkCache.Unlock()
	if kept, ok := walkCache.read[s.dir]; ok && kept.walkSize == found.walkSize && kept.pullSize == found.pullSize && kept.walkTime.Equal(found.walkTime) && kept.pullTime.Equal(found.pullTime) {
		return kept.walk, true
	}
	var stored struct {
		WrittenAt, Viewer, HeadSHA string
		Number                     int
		Tour                       struct{ Scenes []struct{ Ask string } }
	}
	var pull struct{ Repo, Title, State, HeadSHA string }
	if json.Unmarshal(s.read("walkthrough.json", ""), &stored) != nil || stored.WrittenAt == "" ||
		json.Unmarshal(s.read("pull.json", ""), &pull) != nil || pull.Repo == "" {
		return listedWalk{}, false
	}
	found.walk = listedWalk{
		Repo: pull.Repo, Number: stored.Number, Title: pull.Title, State: pull.State, WrittenAt: stored.WrittenAt, HeadSHA: stored.HeadSHA,
		Scenes: len(stored.Tour.Scenes), Moved: stored.HeadSHA != pull.HeadSHA, viewer: stored.Viewer,
	}
	for _, scene := range stored.Tour.Scenes {
		if scene.Ask != "" {
			found.walk.Asks++
		}
	}
	walkCache.read[s.dir] = found
	return found.walk, true
}

// viewersWalks are the walkthroughs made for the account gh signs in with
// now, the newest first: the repository's, or with d.all every one there is.
func (d *dashboard) viewersWalks(ctx context.Context) []listedWalk {
	var repos []string
	if d.all {
		for _, owner := range folders(rootDir()) {
			repos = append(repos, folders(owner)...)
		}
	} else {
		repos = []string{d.store.dir}
	}
	walks := []listedWalk{}
	for _, repo := range repos {
		for _, dir := range folders(filepath.Join(repo, "pulls")) {
			if walk, ok := (&Store{dir: dir}).listedWalk(); ok && isViewer(ctx, walk.viewer) {
				walks = append(walks, walk)
			}
		}
	}
	sort.Slice(walks, func(a, b int) bool { return walks[a].WrittenAt > walks[b].WrittenAt })
	return walks
}

// folders are the paths of the folders in dir, none when it is not there.
func folders(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var found []string
	for _, entry := range entries {
		if entry.IsDir() {
			found = append(found, filepath.Join(dir, entry.Name()))
		}
	}
	return found
}
