# gh hud

A `gh` extension that answers two questions about a repository: what needs me, and what is everyone else doing.

It runs on your computer and reads GitHub through the `gh` you are already signed in to. There is nothing to host, no token to paste and no app to install on the organization. The one exception is optional: to show issues from Linear it needs a Linear API key (see [Issues from Linear](#issues-from-linear)).

## Install

You need the [GitHub CLI](https://cli.github.com), signed in (`gh auth login`). Then:

```bash
gh extension install driver-ai/gh-hud
```

`gh extension upgrade hud` gets a newer version later. Nothing else is required; [What it needs](#what-it-needs) lists what the optional parts use.

## Use it

```bash
gh hud
```

Run it inside a clone of the repository to show that repository. Run elsewhere, it opens the page of all repositories. It collects from GitHub (about fifteen seconds the first time, five after that), opens the dashboard in your browser, and collects that repository again every five minutes while it runs. Each repository is at its own address, such as `http://127.0.0.1:7857/owner/name/`, and `http://127.0.0.1:7857/` is what needs you in all of them. Reloading the page collects straight away: it shows what it has, and the new collection replaces it part by part. Open pull requests, notifications and the newest CI runs land first, within two to four seconds; merged pull requests and releases follow. The refresh button on the Notifications card collects only your notifications.

A repository's page has three views, each at its own address:

- **Focus** is what needs you: your queue, your work, reviews, CI and notifications.
- **Pulse** is what everyone is doing: people, changes to code you last edited, releases and numbers.
- **Stale** is what nobody is doing: open pull requests with no activity in 30 days, grouped by who opened them, and issues in progress in Linear that have gone as long. It is a list to close from or ask about, and nothing on it counts as needing you. A group's count opens the same pull requests on GitHub, and **Close** on a row closes that one from here (see below).

| Command | What it does |
| --- | --- |
| `gh hud` | Open the dashboard |
| `gh hud sync` | Collect once and exit |
| `gh hud digest` | Print the summary an agent reads |
| `gh hud mcp` | Run the MCP server |
| `gh hud linear` | Say whether Linear is connected; `login` and `logout` store and remove its key |
| `gh hud version` | Print which version this is; `--version` does the same |
| `gh hud licenses` | Print its license, and those of the software inside |

`--repo owner/name` shows another repository from any folder, `--read-only` never changes anything on GitHub, and `gh hud help` lists the rest.

## All repositories

The page at `http://127.0.0.1:7857/`, called All repositories, shows what needs you across every repository you can see: your open pull requests changed in the last 90 days, pull requests asking you for review, and your notifications from every repository. Each row names its repository and links to that repository's page. Reviews asked only of one of your teams have a card of their own and are not counted as needing you. A filter by owner appears when the items come from more than one owner. When nothing needs you, the page lists repositories to open instead.

It has no CI, releases, Pulse or Stale view, or "files you last edited" marks: those are on a repository's page. It has an agent briefing of its own (see below). It is collected when `gh hud` starts, when you open the repository menu and its counts are over five minutes old, and every five minutes while a tab has it open. Done and Snooze are shared with each repository's page, so a mark made in one shows in the other.

## Other repositories

The repository's name in the page's header is a menu, with All repositories first. It has a field to find a repository or type any `owner/name`, or paste a github.com address, then the repositories you have opened before, and the others where you have open pull requests or reviews waiting, with how many. Each row is a link, so Cmd or Ctrl-click opens it in another tab. One `gh hud` shows any number of repositories, in different tabs at the same time. The repository you open in the page becomes the last one shown, which `gh hud sync`, `gh hud digest` and the MCP server follow when run outside a clone without `--repo`.

The repository `gh hud` was started for is collected again on the `--every` timer. Any other is collected when you open it, and again only while a tab has it open: it stops about three minutes after the last tab closes. Each repository keeps its own triage and catch-up setting in the browser, and the tab's title starts with its name.

A tab also says how many items need you, so you can tell without bringing it to the front: the title opens with the count, as in `(2) name · owner · gh hud`, and the tab's icon becomes the number. It is the count on the Focus tab, and on All repositories the count across every repository. With nothing waiting, the title has no count and the icon is the mark from the page's header.

Other websites are kept from reaching the dashboard through your browser: requests your browser marks as coming from them are refused, and the dashboard cannot be shown in a frame. A link on another website to a repository you have not opened does not open it by itself. The page says "You followed a link from another site to owner/name." and waits for your click.

## What it changes on GitHub

Four things. Two are on a notification: **Done** marks it done in your GitHub inbox, and **Unsubscribe** does the same and stops its notifications unless you are mentioned. Each waits a few seconds for Undo before it reaches GitHub.

The third is **Close**, on a row of Stale pull requests you point at. It shows where GitHub lets you close the pull request, and asks before it does anything: the question shows the comment it will post in your name, which you can change or clear. A dependency update starts with none. Once you confirm, the comment is posted and the pull request closed. Its branch is kept, so reopening it on GitHub puts it back.

The fourth is **Share on the pull request**, on a walkthrough your agent made. It posts the walkthrough as a comment in your name, or replaces the one you posted before ([Sharing a walkthrough](#sharing-a-walkthrough)).

Snooze, Done on anything else, and every other control only change a file on your computer. With `--read-only`, Done stays on your computer and the other three are not offered.

It works the other way too: the dashboard lists your GitHub inbox, so a notification you mark done on github.com is gone here at the next update.

## Issues from Linear

Optional. Without it the dashboard is complete and asks Linear nothing.

Create a personal API key in Linear's settings, under Security & access. Read access is all gh hud uses. Then:

```bash
gh hud linear login
```

That asks for the key and stores it in your macOS Keychain. It is never written to a file of gh hud's and is only ever sent to Linear. On another system, or instead of the Keychain, set `LINEAR_API_KEY`. An open dashboard picks the key up at its next collection.

```bash
gh hud linear
```

That says who the key signs in as and, in a clone or with `--repo`, which teams the repository's page asks about, how many issues it read and who it could not match to a GitHub login. `gh hud linear logout` removes the key.

With a key, each collection reads two things from Linear:

- Issues that are assigned to someone and in progress or to do, in the teams this repository's work is tracked in. Those are the teams whose issue keys, such as `ENG-1234`, are in the title or branch of at least two of its pull requests.
- The issue behind each open pull request and each one merged in the last 14 days, whatever its state.

They show in three places. **Assigned to you in Linear**, under Your work in Focus, lists yours. **Next, in Linear**, under each person in Pulse, lists theirs. **Stale issues in Linear**, in Stale, lists those in progress that have not changed in 30 days, whoever has them. An issue key anywhere on the page links to its issue and says its state on hover.

A Linear user is matched to a GitHub login in this order: the key's owner is you; then the GitHub account the user connected to Linear; then a name that exactly one person on the repository has on GitHub. Anyone left over is named by `gh hud linear`, and `linear.people` in `context.json` settles them.

gh hud only reads from Linear. If Linear cannot be reached, the issues read last stay, with a line saying so. If Linear refuses the key, the issues go and the page says to log in again. Neither stops the rest of the dashboard.

## The agent briefing

The dashboard is complete without an agent. With one, lines marked with a spark carry its reading: what to do first and why.

The page is compiled into the binary, so an agent cannot change how it looks. It can only call two MCP tools:

- `hud_digest` describes the repository for you. On a busy repository it runs past a hundred thousand characters, most of it the descriptions of open pull requests and each teammate's pull requests: what merged in the last 30 days and what is open.
- `hud_save_briefing` stores a short briefing, a one-sentence summary of each open pull request from its description, and the streams each person's pull requests fall into. Lines over their length limit, ids that are not in the digest, and a pull request filed under someone who did not write it, are refused.

With [Claude Code](https://claude.com/claude-code) installed, the briefing at the top of the dashboard has an **Update briefing** button. It runs `claude` once, without a terminal, giving it those two tools and nothing else. That takes a minute or two and counts toward your Claude usage, so it only runs when you click. `--briefing-model sonnet` picks the model it uses.

A briefing does not change until it is written again, so the page says how it has aged. A point whose pull request has merged or closed since is crossed out. The line under the points says how long ago the agent wrote them and what has changed since, such as a review asked of you or new notifications about you. When a lot has changed, or the pull request every point names is done, the briefing folds away under **Earlier briefing** and the card says it is out of date. None of this runs an agent: it compares the collection with what the briefing was written from.

`gh hud --auto-briefing` lets the dashboard start that run itself. It is off unless you ask for it, and it is held back so that it does not spend your usage on a briefing nobody reads:

- **Enough has changed.** Each briefing is saved with the facts it was written from (`briefed.json`). After every collection the new facts are compared with them and each difference is weighed. A review asked of you, a new failing check or conflict on your pull request, changes requested, or new activity on a notification is enough alone. Someone else's pull request opening or merging counts a tenth of that. A collection that changed nothing starts nothing.
- **It held.** A later collection must find the same, at least half of `--every` after the first that did (two and a half minutes by default). A check that fails and passes on another try does not count, and pressing Refresh does not hurry it.
- **The page is in view.** What adds up while the tab is hidden waits, and costs one run when you come back.
- **Not too often.** At most one automatic run every 30 minutes and 12 a day, failed ones included, counted across every repository and the All repositories page together. The count is kept by the running `gh hud`, so starting it again starts the count again. After an automatic run fails the wait doubles each time, up to a day, until a briefing is written again. Update briefing still works whenever you click it.

To update it from your own agent session instead, add the server to Claude Code:

```bash
claude mcp add gh-hud -- gh hud mcp
```

Then ask your agent to "update gh hud". An open dashboard picks the briefing up within twenty seconds.

The All repositories page has a briefing of its own, written the same way: Update briefing there runs `claude` with `gh hud mcp --all`, whose two tools describe and save the view of all repositories instead of one. That briefing is up to four points, ranked by their order, each with the action it asks of you (reply, review, fix, merge, close or look) and the repository it is about, a note on why each item matters, a one-sentence summary of each open pull request, and a reading of your notifications. What you marked Done or Snoozed is left out of what the agent reads. `gh hud digest --all` prints what it reads, and `claude mcp add gh-hud-all -- gh hud mcp --all` adds that server to your own agent.

## A pull request as a walkthrough

A large pull request is hard to take in from its diff. Each pull request has a page of its own, at `/<owner>/<repo>/pull/<number>/` on the dashboard's address and linked as **Walkthrough** in the details its row expands to. The page shows the description beside what the diff is made of: how much is source, tests, migrations and the rest.

With Claude Code installed the page has a **Make walkthrough** button. It runs `claude` once, as Update briefing does, with four MCP tools and nothing else:

- `hud_pull_request` returns the description, the diff with source first and tests last, the instructions for writing a walkthrough, and a worked example.
- `hud_pull_diff` returns the files that did not fit in the first answer, when the diff is very large.
- `hud_pull_screenshot` shows the agent one of the screenshots in the description.
- `hud_save_walkthrough` stores the walkthrough.

A walkthrough opens with what you have to decide: the questions its scenes raise, ranked by your agent with the one that matters most first, each a link to its scene. Five are shown and the rest are a click away, so none is dropped without your knowing. Then come four to ten scenes, each a sentence, a picture and at most two short notes: what a user would see, how the parts are wired, and what is worth reading closely, including anything the description leaves out or gets wrong. The agent writes data, not a page. Every picture is one of a fixed set the page knows how to draw: a screenshot from the description, what the interface says and when, wording before and after, a diagram of parts, a series of steps, a timeline, lines of the diff, a table, a few numbers, and the description set against the code.

Most pull requests have no interface to show, so the critical code is part of the walkthrough: a scene under **Worth reading** is refused unless it shows the lines themselves (or sets the description against them). They are numbered as in the file, the one to four to read first are marked, and **In the file** opens the whole file's diff at them. Lengths are limited too, since a walkthrough that is long to read has missed the point.

The page holds the agent to the diff in three ways:

- A walkthrough the page could not draw is refused, with what to fix.
- Every string a picture presents as quoted is looked for in the diff, and the interface's wording in the very file it is shown with. The agent is told which were not found and saves again. Any still missing are listed under the scene that shows them.
- The last scene is counted by the page, not written by the agent: how much of the diff appeared in a scene, how much is tests that were only summed up, and which files appear in no scene.

No picture is a drawing of a screen. An agent reading code gets the words right and the layout, colours and buttons wrong, and nothing can check those. So the interface is shown as a table of its wording: when it appears, what it says and which file that is in, with a value the code fills in named and set apart. What it looks like comes from the author's own screenshots, which the agent looks at and puts in the scenes they show. Any it leaves out are in the last scene.

Screenshots are fetched through `gh`, so those of a private repository show too, and a copy is kept with the pull request's files. Only images uploaded to GitHub are: one hosted anywhere else stays a link, and a video is not shown.

Making one takes a few minutes and counts toward your Claude usage, so it only ever runs when you click: a pull request of about 6,000 changed lines took three, and one of about 26,000 took five. `--walkthrough-model sonnet` picks the model. The walkthrough is kept until you make it again.

GitHub does not give the diff of a pull request over 20,000 lines or 300 files. For one that large, gh hud fetches its two ends from the repository with `git`, signed in through `gh`, makes the diff itself and removes the copy. What then limits a walkthrough is how much your agent can read in one run: the largest tried was 26,000 changed lines in 190 files. The last scene always lists the files that are in no scene.

### Finding one again

A pull request your agent has made a walkthrough of carries a **Walkthrough** label wherever the dashboard lists it, on All repositories too, and the label opens it. Point at it for how many scenes it has, how much there is to decide and when it was made. It turns orange once the pull request has newer commits.

The **Walkthroughs** card on Pulse lists them all, the newest first, including those whose pull request has merged or closed since. It shows once there is one. Both are about walkthroughs made on this computer: one a teammate shared is found when you open the pull request's page.

### Sharing a walkthrough

**Share on the pull request** posts your walkthrough as a comment, so a teammate who opens the pull request in gh hud sees it without making it again. Nothing is shared until you click, and making it again does not change the comment until you click **Update the shared walkthrough**.

The comment has two halves. The first is for someone reading GitHub without gh hud: the headline, each scene in a sentence, the questions to decide, who made it, when, and from which commit. The second is the whole walkthrough, compressed, inside an HTML comment that GitHub does not draw. A walkthrough of 26,000 changed lines made a comment of about 19,000 characters, of the 65,536 GitHub takes. The size goes with the number of scenes, which stops at ten, not with the size of the pull request, and a walkthrough too long to share is refused when the agent saves it.

A teammate's gh hud does not take the comment on trust:

- It shows a walkthrough only from you or from someone GitHub counts as the repository's owner, a member or a collaborator, since anyone may comment on a public pull request.
- While the pull request is at the commit the walkthrough was made from, it checks it against the diff it fetched itself and counts the quoted strings again.
- It shows the newest one, yours or a shared one, and says whose agent made it.

### When the pull request has changed

A walkthrough records the commit it was made from, the branch the pull request went into, when it was made, and a short mark of what the diff changed: one for the whole diff and one for each file a scene was drawn from. A mark is taken from the lines a file adds and removes, not from where they sit.

So when the head commit moves, the page says how many commits were added, and then one of three things: the pull request changes exactly what it did, as after a rebase or a merge of its base, so every scene still holds; which scenes were drawn from files that have changed, each marked **Changed since this was made**; or that what changed is in files no scene was drawn from. It also says when the branch was rewritten, and when the pull request was pointed at another branch.

## Working on gh hud

It takes [Go](https://go.dev/dl/), in the version `go.mod` names or later. In a clone of this repository, build it and make `gh hud` run that build:

```bash
go build -o gh-hud .
```

```bash
gh extension install .
```

If you installed a release before, remove it first with `gh extension remove hud`. Then run:

```bash
gh hud --dev
```

With `--dev` the dashboard serves `web/index.html`, and a pull request's page `web/pull.html`, from the source beside the binary instead of the copy compiled in, and an open page reloads itself within a second of a save. The dashboard keeps its scroll position. Changes to the Go code still need `go build -o gh-hud .` and a restart.

Without `--dev` the page comes only from the binary, which is what keeps an agent from changing it.

## Where things are kept

`~/Library/Application Support/gh-hud/<owner>/<repo>/` on a Mac, `~/.config/gh-hud/` on Linux and `%AppData%\gh-hud\` on Windows. Beside those folders are `all.json`, the snapshot of the All repositories page, `all-briefing.json`, its briefing, written by an agent through `gh hud mcp --all`, `all-briefed.json`, the facts that briefing was written from, `commit-emails.json`, the addresses found on your commits (never shown on the page), and `last.txt`, the name of the repository shown last. Inside each folder:

| File | Written by |
| --- | --- |
| `data.json` | `gh hud`, from GitHub |
| `briefing.json` | An agent, through `hud_save_briefing` |
| `briefed.json` | `hud_save_briefing`: the facts the briefing was written from, for `--auto-briefing` |
| `state.json` | The dashboard: Done, Snooze, the catch-up window |
| `history.git` | `gh hud`, from GitHub: commits and file names of the default branch, no file contents |
| `context.json` | You, optionally |

A pull request whose page you opened also has a folder, `pulls/<number>/`: `pull.json` is the pull request and its diff, from GitHub, `walkthrough.json` is the walkthrough an agent saved through `hud_save_walkthrough`, with what gh hud found when it checked it, `shared.json` is the walkthroughs last found in the pull request's comments, and each `image-` file is a screenshot from its description.

`history.git` is what "files you last edited" is worked out from. Your own clone's history is never read or fetched into. A busy repository with 5,400 commits in six months took 23 MB and about three seconds to fetch, then about a second to update. If the first fetch takes over ten seconds, the dashboard opens without those marks and adds them when the history arrives.

`context.json` is your own settings for that repository. Nothing in it is on by default, and it may hold:

| Key | What it adds |
| --- | --- |
| `"issueUrl": "https://tracker.example/issue/{id}"` | Links on issue keys |
| `"areas": ["frontend"]` | A "Your areas" filter on the review queue |
| `"dependabotManifests": ["frontend/package-lock.json"]` | A Dependabot alerts card with the open alerts for those manifests, most severe first |
| `"commitEmails": ["you@work.example"]` | Only if gh hud misses some of your commits: other addresses you commit under, counted as yours for "files you last edited" |
| `"linear": {"teams": ["ENG"], "people": {"Dana Okafor": "dana-o"}}` | Only with a Linear key, and only where the defaults are wrong. `teams` names the Linear teams to ask about instead of the ones the pull requests name. `people` says who is who: a Linear name or email address, then a GitHub login |
| `"hideWorkflows": ["Nightly cleanup"]` | Workflows to leave out of the CI card, by name |
| `"sideCards": ["dependabot", "notifications", "ci"]` | Your own order for the cards in the right column of Focus. The ones you leave out follow in the usual order: Notifications, Dependabot alerts, CI |

The alerts card needs permission to read the repository's Dependabot alerts. Without it the card stays away and the rest of the dashboard is unchanged.

## What it needs

- `gh`, signed in with the `repo` scope.
- A browser that can reach `fonts.googleapis.com` and `github.com`: the pages take their typeface from Google Fonts and people's pictures from GitHub. Without the first they use your system's font.
- For Update briefing and Make walkthrough: `claude` on your `PATH`, signed in.
- For issues from Linear: a Linear personal API key with read access.
- For "files you last edited", and for a pull request too large for GitHub to diff: `git` on your `PATH`. Without it the dashboard is complete apart from those marks, and such a pull request has no page. Your commits are found by your global `user.email`, the two no-reply addresses GitHub writes for your account, and the addresses on your own recent commits in each repository that GitHub links to your account, so a work or older address is found without setup. Those are asked for once per repository a week and kept in `commit-emails.json`. If gh hud still misses some of your commits, list their address as `commitEmails` in `context.json`.

## License

MIT, in [LICENSE](LICENSE). The software inside the binary is listed with its licenses in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), and `gh hud licenses` prints both.
