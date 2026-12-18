# Working on gh hud

gh hud is public, and the people who build it use it on private repositories. Its dashboard, walkthroughs and saved data are full of real names, pull request titles, issue keys and code from those repositories. None of that may end up here.

## Never copy real data into this repository

This covers code, tests, fixtures, comments, docs, commit messages and pull request descriptions:

- **People:** no real names, logins or email addresses. Invent them: `dana-o`, "Priya Nair", `sam@acme.example`.
- **Organizations and repositories:** use `acme/billing`, `owner/name` or `example.com`. The one real name that belongs here is this repository's own, `driver-ai/gh-hud`.
- **Issue keys:** use the `ENG` team, as in `ENG-1234`. Never a key from a real tracker.
- **Pull requests and issues:** invent titles, numbers and descriptions. Do not copy them from a dashboard, a walkthrough or `gh` output, even reworded.
- **Code and diffs:** never paste code from another repository, including what a walkthrough quotes.
- **Screenshots and recordings:** only of invented data. A real dashboard shows real people and work.
- **Paths and machines:** no home folders, hostnames or anything from `~/Library/Application Support/gh-hud/`.

When a bug only shows on real data, rebuild the smallest invented case that shows it, and test that.

## Commit messages and pull requests

Describe the change to gh hud itself. Do not say which repository, person or pull request a bug was found on.

## Checking

`go vet ./...` and `go test ./...` must pass, and `gofmt -l .` print nothing. The tests' fixtures follow the rules above; keep it that way.

Maintainers may run a local hook that blocks commits naming people, pull requests or issue keys from their own saved gh hud data. If it stops you, change the text. Do not get around it.
