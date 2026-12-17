package main

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
)

const ownershipWindowDays = 180

type fileCommit struct {
	when   time.Time
	mine   bool
	author string
}

// fileHistory maps a path to its commits on the default branch, oldest first.
type fileHistory map[string][]fileCommit

// loadFileHistory reads gh hud's copy of the default branch's history,
// which is the only source that answers "who last edited this file" without
// one API request per commit. With no copy to read it returns nil and
// ownership is left out.
func loadFileHistory(ctx context.Context, source historyCopy, wait historyWait, myEmails map[string]bool) fileHistory {
	if !source.prepare(ctx, wait) {
		return nil
	}
	// The copy holds no file contents, and nothing here needs any: git must
	// not go to GitHub for them. The output is read line by line, so it must
	// not depend on the viewer's git settings: paths are compared with
	// GitHub's, which are never quoted, and a signature check would add lines.
	out, err := source.git(ctx, []string{"GIT_NO_LAZY_FETCH=1"},
		"-c", "core.quotePath=false", "-c", "log.showSignature=false", "log", "refs/heads/"+source.branch,
		"--since="+itoa(ownershipWindowDays)+".days", "--no-merges", "--no-renames",
		"--name-only", "--format=@%an%x09%ae%x09%aI")
	if err != nil {
		return nil
	}
	history := fileHistory{}
	var current *fileCommit
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "@") {
			parts := strings.SplitN(line[1:], "\t", 3)
			if len(parts) != 3 {
				current = nil
				continue
			}
			when, err := time.Parse(time.RFC3339, parts[2])
			if err != nil {
				current = nil
				continue
			}
			current = &fileCommit{when: when, mine: myEmails[strings.ToLower(parts[1])], author: parts[0]}
		} else if line != "" && current != nil {
			history[line] = append(history[line], *current)
		}
	}
	for _, commits := range history {
		sort.SliceStable(commits, func(a, b int) bool { return commits[a].when.Before(commits[b].when) })
	}
	return history
}

type Touch struct {
	Path      string  `json:"path"`
	Share     float64 `json:"share"`
	MyCommits int     `json:"myCommits"`
	LastMine  string  `json:"lastMine"`
}

// touchesMine lists the files in a pull request that the viewer was the last
// to edit before it opened. The pull request's own commits are in the history
// once it merges, so its author's commits from the three weeks before it
// opened do not count as "before".
func touchesMine(paths []string, authorName string, createdAt string, history fileHistory) []Touch {
	found := []Touch{}
	created, err := time.Parse(time.RFC3339, createdAt)
	if err != nil || history == nil {
		return found
	}
	grace := created.AddDate(0, 0, -21)
	for _, path := range paths {
		var before []fileCommit
		for _, commit := range history[path] {
			if !commit.when.Before(created) {
				continue
			}
			if authorName != "" && commit.author == authorName && commit.when.After(grace) {
				continue
			}
			before = append(before, commit)
		}
		if len(before) == 0 || !before[len(before)-1].mine {
			continue
		}
		mine := 0
		for _, commit := range before {
			if commit.mine {
				mine++
			}
		}
		found = append(found, Touch{
			Path:      path,
			Share:     math.Round(float64(mine)/float64(len(before))*100) / 100,
			MyCommits: mine,
			LastMine:  before[len(before)-1].when.UTC().Format(time.RFC3339),
		})
	}
	sort.Slice(found, func(a, b int) bool {
		if found[a].MyCommits != found[b].MyCommits {
			return found[a].MyCommits > found[b].MyCommits
		}
		return found[a].Path < found[b].Path
	})
	return found
}
