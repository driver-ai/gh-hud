package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// "Files you last edited" needs to know which commits are the viewer's, and a
// commit says only its author's address. The viewer's addresses come from,
// in order of cost:
//
//   - the two no-reply forms GitHub writes for the account, worked out from
//     its id and login;
//   - git's global user.email, read from gh hud's own folder, so the same
//     whichever folder gh hud runs in;
//   - the addresses on the viewer's own recent commits in each repository,
//     as GitHub links commits to accounts: whatever address the viewer
//     actually used there, a work one, an old one, one set for that clone
//     alone. One request, with no scope beyond what gh already has, and
//     remembered (see commitEmailsFile);
//   - the commitEmails setting in context.json, for any it still misses.
//
// GitHub's own list of the account's addresses needs a scope gh does not ask
// for, and the git config of the viewer's clone is not read, since gh hud
// keeps its own copy of the history and need not run in a clone at all.

const (
	// commitEmailsFile keeps the addresses found on each account's commits,
	// at the top of the data folder, where no owner can collide with it since
	// logins have no dots. It is never served.
	commitEmailsFile = "commit-emails.json"
	// emailsRecheck is how long a repository's commits answer for the viewer's
	// addresses before they are asked for again.
	emailsRecheck = 7 * 24 * time.Hour
)

// accountEmails is what is remembered for one account: its addresses, and
// when each repository's commits were last asked about.
type accountEmails struct {
	Emails  []string          `json:"emails"`
	Checked map[string]string `json:"checked"`
}

// emailsFile serializes reading and writing commitEmailsFile in this process.
var emailsFile sync.Mutex

// myEmails is every address the viewer's commits may carry, lower-cased.
func myEmails(ctx context.Context, repo Repo, login string, id int64, named []string) map[string]bool {
	emails := map[string]bool{
		strings.ToLower(login) + "@users.noreply.github.com":                      true,
		fmt.Sprintf("%d+%s@users.noreply.github.com", id, strings.ToLower(login)): true,
	}
	if out, err := run(ctx, rootDir(), "git", "config", "--global", "user.email"); err == nil {
		if email := strings.ToLower(strings.TrimSpace(string(out))); email != "" {
			emails[email] = true
		}
	}
	for _, email := range detectedEmails(ctx, repo, login) {
		emails[email] = true
	}
	for _, email := range named {
		emails[email] = true
	}
	return emails
}

// detectedEmails is the addresses found on the account's commits so far,
// across every repository asked about. This repository's commits are asked
// about when they never were, or not for emailsRecheck. A repository that
// is not there, or has no commits, counts as asked; a failure that may pass,
// such as no network or a rate limit, does not.
func detectedEmails(ctx context.Context, repo Repo, login string) []string {
	root := &Store{dir: rootDir()}
	slug, who := strings.ToLower(repo.Slug()), strings.ToLower(login)
	// read is the file's accounts and this one's entry, made if missing.
	read := func() (map[string]*accountEmails, *accountEmails) {
		accounts := map[string]*accountEmails{}
		_ = json.Unmarshal(root.read(commitEmailsFile, "{}"), &accounts)
		account := accounts[who]
		if account == nil {
			account = &accountEmails{Emails: []string{}}
			accounts[who] = account
		}
		if account.Checked == nil {
			account.Checked = map[string]string{}
		}
		return accounts, account
	}

	emailsFile.Lock()
	_, account := read()
	emailsFile.Unlock()
	if at, err := time.Parse(time.RFC3339, account.Checked[slug]); err == nil && time.Since(at) < emailsRecheck {
		return account.Emails
	}
	// GitHub is asked without the lock, which every other repository's
	// collection takes to read its addresses: a request that hangs must not
	// hold them. Two collections of one repository may both ask; the file is
	// read again before it is written, so neither loses the other's.
	found, err := commitEmailsIn(ctx, repo, login)
	if err != nil && !answered.MatchString(err.Error()) {
		return account.Emails
	}

	emailsFile.Lock()
	defer emailsFile.Unlock()
	accounts, account := read()
	set := map[string]bool{}
	for _, email := range append(account.Emails, found...) {
		set[email] = true
	}
	account.Emails = sortedKeys(set)
	account.Checked[slug] = time.Now().UTC().Format(time.RFC3339)
	if raw, err := json.Marshal(accounts); err == nil {
		_ = root.write(commitEmailsFile, raw)
	}
	return account.Emails
}

// answered matches GitHub saying the repository is not there or has no
// commits, which asking again soon would not change. A refusal may pass:
// the rate limit, an expired token, single sign-on not yet authorized.
var answered = regexp.MustCompile(`HTTP (404|409)`)

// commitEmailsIn is the author addresses of the account's commits in the
// repository over the ownership window, as far as one page of them goes:
// the commits GitHub links to the account, by any address it knows for it.
func commitEmailsIn(ctx context.Context, repo Repo, login string) ([]string, error) {
	since := time.Now().AddDate(0, 0, -ownershipWindowDays).UTC().Format(time.RFC3339)
	var commits []struct {
		Commit struct {
			Author struct {
				Email string `json:"email"`
			} `json:"author"`
		} `json:"commit"`
	}
	query := url.Values{"author": {login}, "since": {since}, "per_page": {"100"}}
	if err := ghJSON(ctx, &commits, "api", "repos/"+repo.Slug()+"/commits?"+query.Encode()); err != nil {
		return nil, err
	}
	emails := []string{}
	for _, commit := range commits {
		if email := strings.ToLower(strings.TrimSpace(commit.Commit.Author.Email)); email != "" {
			emails = append(emails, email)
		}
	}
	return emails, nil
}

// addressesKey stands for a set of addresses in a snapshot, so a later
// collection can tell whether marks were worked out for the same ones
// without the snapshot carrying the addresses themselves.
func addressesKey(emails map[string]bool) string {
	sum := sha256.Sum256([]byte(strings.Join(sortedKeys(emails), "\n")))
	return hex.EncodeToString(sum[:8])
}
