package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// GitHub does not give the diff of a pull request over 20,000 lines or 300
// files. The repository itself has no such limit, so a pull request that
// large is diffed here with git: the two commits are fetched without their
// file contents, and the diff then asks for only the files that differ.

// gitDiffLimit is how long fetching and diffing may take. A pull request this
// large is tens of thousands of lines, which is seconds on most repositories.
const gitDiffLimit = 5 * time.Minute

// tooLarge says GitHub refused a diff for its size, by lines or by files.
func tooLarge(err error) bool {
	said := err.Error()
	return strings.Contains(said, "too_large") || strings.Contains(said, "maximum number of")
}

// mergeBase is the commit a pull request's diff starts from: where its head
// left its base. GitHub works it out, which saves fetching the history of
// both to find it.
func mergeBase(ctx context.Context, repo Repo, base, head string) (string, error) {
	out, err := run(ctx, "", "gh", "api", "repos/"+repo.Slug()+"/compare/"+base+"..."+head, "--jq", ".merge_base_commit.sha")
	if err != nil {
		return "", err
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", fmt.Errorf("GitHub did not say where %s left %s", head, base)
	}
	return sha, nil
}

// gitDiff is the diff from one commit to another of the repository at url,
// as `gh pr diff` would print it. It is made in a copy inside dir that holds
// the two commits and nothing else, and the copy is removed afterwards: what
// is kept of a pull request is its diff, not the repository's files.
func gitDiff(ctx context.Context, url, dir, from, to string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitDiffLimit)
	defer cancel()
	scratch := historyCopy{dir: filepath.Join(dir, "diff.git"), url: url}
	_ = os.RemoveAll(scratch.dir)
	defer os.RemoveAll(scratch.dir)
	if _, err := scratch.git(ctx, nil, "init", "--bare", "--quiet", scratch.dir); err != nil {
		return "", err
	}
	// A named remote is what lets git ask for file contents later, when the
	// diff needs them.
	if _, err := scratch.git(ctx, nil, "remote", "add", "origin", url); err != nil {
		return "", err
	}
	signIn := ghSignIn(url)
	fetch := append(append([]string{}, signIn...), "fetch", "--quiet", "--no-tags", "--depth=1", "--filter=blob:none", "origin", from, to)
	if _, err := scratch.git(ctx, nil, fetch...); err != nil {
		return "", err
	}
	// The viewer's own git settings must not change what the diff looks like.
	diff := append(append([]string{}, signIn...),
		"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false", "-c", "core.quotePath=true",
		"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--find-renames", from, to)
	out, err := scratch.git(ctx, nil, diff...)
	if err != nil {
		return "", err
	}
	return string(out), nil
}
