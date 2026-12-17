package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// gh hud keeps its own copy of each repository's history beside the
// snapshot, so ownership works for any repository from any folder and a clone
// of the viewer's is never read or fetched into. The copy is a bare
// repository with every commit and tree of the default branch but no file
// contents, which is all `git log --name-only` needs. It must hold the whole
// branch: cutting it at a date (--shallow-since, --depth) drops commits inside
// the ownership window.

const (
	// A copy a little out of date only makes ownership a little out of date,
	// so a refresh that fails (no network, another process fetching into the
	// same copy) or runs long is not worth stopping a collection for.
	refreshLimit = 30 * time.Second
	// The first fetch takes seconds on most repositories and minutes on a
	// very large one.
	firstFetchLimit = 10 * time.Minute
)

// historyCopy is where one repository's history is kept and where it is
// fetched from. A default branch that changes is fetched into the same copy.
type historyCopy struct {
	dir    string
	url    string
	branch string
}

func (s *Store) history(repo Repo) historyCopy {
	return historyCopy{dir: s.path("history.git"), url: repo.URL, branch: repo.Branches.Default}
}

// historyWait is what a collection does when the copy has not been made yet.
type historyWait struct {
	// process is the context the first fetch runs under. It outlives any one
	// collection, so a collection that stops waiting does not cut it off.
	process context.Context
	// patience is how long a collection waits for the first fetch before it
	// goes ahead without ownership.
	patience time.Duration
	// landed, when set, is called once a first fetch that a collection
	// stopped waiting for has succeeded, so that another can show ownership.
	landed func()
}

// untilMade is for a command that ends when its collection does. Ending would
// abandon the first fetch, so the collection waits for it to finish.
func untilMade(process context.Context) historyWait {
	return historyWait{process: process, patience: firstFetchLimit}
}

// prepare refreshes the copy, or makes it when there is none, and says
// whether there is one to read.
func (h historyCopy) prepare(ctx context.Context, wait historyWait) bool {
	// An empty repository has no default branch and no history to keep.
	if h.branch == "" {
		return false
	}
	if h.ready(ctx) {
		ctx, cancel := context.WithTimeout(ctx, refreshLimit)
		defer cancel()
		_ = h.fetch(ctx)
		return true
	}
	return h.awaitFirst(ctx, wait)
}

// ready says the copy holds the default branch. A first fetch that was cut
// off leaves a repository without it, which the next one simply fetches again.
func (h historyCopy) ready(ctx context.Context) bool {
	_, err := h.git(ctx, nil, "rev-parse", "--verify", "--quiet", "refs/heads/"+h.branch)
	return err == nil
}

// fetch brings the copy's default branch up to date, making the copy first if
// there is none. It signs in through gh over https whatever git is set up to
// use, so it needs no SSH key. It fails for ordinary reasons, such as no
// network or no access, all of which mean no ownership this time and nothing
// more.
func (h historyCopy) fetch(ctx context.Context) error {
	if _, err := os.Stat(filepath.Join(h.dir, "HEAD")); err != nil {
		if _, err := h.git(ctx, nil, "init", "--bare", "--quiet", h.dir); err != nil {
			return err
		}
	}
	_, err := h.git(ctx, nil, append(ghSignIn(h.url),
		"fetch", "--quiet", "--no-tags", "--filter=blob:none", h.url, "+refs/heads/"+h.branch+":refs/heads/"+h.branch)...)
	return err
}

// ghSignIn is the git settings that make a fetch from url sign in through gh
// over https, whatever the viewer's git is set up to use.
func ghSignIn(url string) []string {
	// gh names itself to the extensions it runs. The helper is run by a shell,
	// hence the quotes.
	gh := os.Getenv("GH_PATH")
	if gh == "" {
		gh = "gh"
	}
	helper := "!'" + strings.ReplaceAll(gh, "'", `'\''`) + "' auth git-credential"
	return []string{"-c", "credential.helper=", "-c", "credential.helper=" + helper,
		// Many set git to rewrite GitHub's https addresses to ssh. A rule for
		// this whole address outranks theirs and keeps it as it is.
		"-c", "url." + url + ".insteadOf=" + url}
}

// firstFetches are the copies this process is making. However many
// collections find a copy missing, each is fetched once at a time.
var firstFetches = struct {
	sync.Mutex
	running map[historyCopy]*firstFetch
	// gaveUp are the copies whose first fetch ran out of time. Git keeps
	// nothing of a fetch that is cut off, so another would start from nothing
	// and run out of time again, at every collection.
	gaveUp map[historyCopy]bool
}{running: map[historyCopy]*firstFetch{}, gaveUp: map[historyCopy]bool{}}

var errFetchTooLong = errors.New("it took over " + firstFetchLimit.String() + " and is not tried again until gh hud restarts")

type firstFetch struct {
	done chan struct{}
	err  error
	// followed keeps a second collection that stops waiting from asking for
	// another follow-up when the copy lands.
	followed sync.Once
}

// awaitFirst makes the copy, or joins the making of it under way, and waits
// up to the collection's patience. A collection that stops waiting goes on
// without ownership, and the fetch carries on without it.
func (h historyCopy) awaitFirst(ctx context.Context, wait historyWait) bool {
	fetch := h.startFirst(wait.process)
	patience := time.NewTimer(wait.patience)
	defer patience.Stop()
	select {
	case <-fetch.done:
		return fetch.err == nil
	case <-ctx.Done():
		return false
	case <-patience.C:
	}
	if wait.landed != nil {
		fetch.followed.Do(func() {
			go func() {
				<-fetch.done
				// A fetch that failed brings nothing new, and asking again
				// would only fail again: an empty repository would never stop.
				if fetch.err == nil {
					wait.landed()
				}
			}()
		})
	}
	return false
}

func (h historyCopy) startFirst(process context.Context) *firstFetch {
	firstFetches.Lock()
	defer firstFetches.Unlock()
	if fetch := firstFetches.running[h]; fetch != nil {
		return fetch
	}
	fetch := &firstFetch{done: make(chan struct{})}
	if firstFetches.gaveUp[h] {
		fetch.err = errFetchTooLong
		close(fetch.done)
		return fetch
	}
	firstFetches.running[h] = fetch
	go func() {
		ctx, cancel := context.WithTimeout(process, firstFetchLimit)
		defer cancel()
		err := h.fetch(ctx)
		tooLong := err != nil && ctx.Err() == context.DeadlineExceeded
		if tooLong {
			err = errFetchTooLong
		}
		// Nothing on the page says why no file is marked as the viewer's, so
		// the terminal does. Stopping gh hud is not a failure to report.
		if err != nil && process.Err() == nil {
			fmt.Fprintln(os.Stderr, "history not fetched, so no files are marked as last edited by you:", err)
		}
		fetch.err = err
		firstFetches.Lock()
		delete(firstFetches.running, h)
		firstFetches.gaveUp[h] = tooLong
		firstFetches.Unlock()
		close(fetch.done)
	}()
	return fetch
}

// git runs git on the copy from the folder that holds it, never from the
// current one, which may be a clone of the viewer's. The copy is named
// outright rather than found from a folder, so a copy that is not a
// repository yet can never be mistaken for one around it. Nobody is there to
// answer a prompt, from git or from ssh: a viewer whose git rewrites https
// addresses to ssh would otherwise be asked for a passphrase mid-collection.
func (h historyCopy) git(ctx context.Context, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"--git-dir=" + h.dir}, args...)...)
	cmd.Dir = filepath.Dir(h.dir)
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_SSH_COMMAND=ssh -oBatchMode=yes"), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("git: %s", detail)
	}
	return out, nil
}
