package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A briefing costs the viewer's Claude usage, so gh hud writes one itself
// only when what it was written from has moved far enough. To tell, each
// briefing is saved with the facts it was written from: a flat list of what
// a reader would act on, without anything that drifts on its own (ages,
// counts of checks still running, the time of the collection). A later
// snapshot's facts are compared with them and every difference is weighed by
// how much it concerns the viewer. Equal facts weigh nothing, so a
// collection that changed nothing never starts an agent.

// factsVersion changes when the facts or their names do, so facts saved by
// another version are not compared with these.
const factsVersion = 1

const (
	// briefedFile holds the facts a repository's briefing was written from.
	briefedFile = "briefed.json"
	// allBriefedFile is the same for the view of all repositories.
	allBriefedFile = "all-briefed.json"
)

// driftThreshold is how much must have changed for a new briefing: one thing
// that needs the viewer now, or many that do not.
const driftThreshold = 10

// facts are keyed by a kind and an id, with a space between: "review pr:12".
// A fact with nothing to tell apart but its presence has the value "".
type facts map[string]string

// briefed is the file: the facts, and the briefing they belong to.
type briefed struct {
	Version int `json:"version"`
	// Briefing is the writtenAt of the briefing these were saved with. A
	// briefing written since by a gh hud that saves no facts has another.
	Briefing string `json:"briefing"`
	Viewer   string `json:"viewer"`
	Facts    facts  `json:"facts"`
}

// factsOfPR adds what the viewer's own pull request says that they would
// act on. Each part is a fact of its own and is left out when there is
// nothing to say, so a part that appears or goes weighs by itself.
func factsOfPR(into facts, pr DigestPR) {
	into["mine "+pr.ID] = ""
	if len(pr.FailedChecks) > 0 {
		failed := append([]string{}, pr.FailedChecks...)
		sort.Strings(failed)
		into["mine.failed "+pr.ID] = strings.Join(failed, "\n")
	}
	if pr.ReviewDecision != "" {
		into["mine.review "+pr.ID] = pr.ReviewDecision
	}
	if pr.Conflicts {
		into["mine.conflicts "+pr.ID] = ""
	}
	if pr.UnresolvedThreads > 0 {
		into["mine.threads "+pr.ID] = strconv.Itoa(pr.UnresolvedThreads)
	}
}

// factOfAbout is what a summary would be written from, shortened to a digest.
func factOfAbout(about DigestAbout) string {
	raw, _ := json.Marshal(about)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

// repoFacts are the facts of a repository's snapshot. Notifications carry
// when they last changed, so new activity on a thread already listed counts.
// Merged pull requests come from the snapshot, not the digest, whose list of
// people is cut to the busiest and would add and drop whole lists at a time.
func repoFacts(snapshot *Snapshot, digest Digest) facts {
	out := facts{}
	for _, pr := range digest.Mine {
		factsOfPR(out, pr)
	}
	for _, pr := range digest.ReviewRequested {
		out["review "+pr.ID] = ""
	}
	for _, pr := range digest.TouchingMine {
		out["touching "+pr.ID] = ""
	}
	for _, notification := range snapshot.Notifications {
		if notification.Reason != "subscribed" {
			out["notif notif:"+notification.ID] = notification.UpdatedAt
		}
	}
	for _, check := range digest.WideFailures {
		out["wide "+check.Name] = ""
	}
	for _, about := range digest.ToSummarize {
		out["open "+about.ID] = factOfAbout(about)
	}
	for _, pr := range snapshot.MergedPRs {
		if pr.Base != snapshot.Branches.Release && !isDepsAuthor(pr.Author) && !isSync(pr, snapshot.Branches.Release) {
			out["merged pr:"+itoa(pr.Number)] = ""
		}
	}
	if digest.Release.LatestTag != "" {
		out["release"] = digest.Release.LatestTag
	}
	return out
}

// briefingFacts is what a repository's briefing is written from. The tool
// that saves a briefing and the dashboard that compares with it later both
// ask here, since only the same inputs on both sides compare as no change.
func briefingFacts(store *Store, snapshot *Snapshot) facts {
	return repoFacts(snapshot, buildDigest(snapshot, store.read("state.json", "{}")))
}

// allBriefingFacts is the same for the view of all repositories.
func allBriefingFacts(snapshot *AllSnapshot) facts {
	return allFacts(snapshot, buildAllDigest(snapshot, folderMarks(), time.Now()))
}

// allFacts are the facts of the view of all repositories. Its digest leaves
// out what the viewer marked done or snoozed, so these do too, and something
// that comes back when its mark ends is new again.
func allFacts(snapshot *AllSnapshot, digest AllDigest) facts {
	out := facts{}
	for _, pr := range digest.PRs {
		switch pr.Asked {
		case "you":
			out["review "+pr.ID] = ""
		case "team":
			out["team "+pr.ID] = ""
		default:
			factsOfPR(out, pr.DigestPR)
		}
	}
	changed := map[string]string{}
	for _, notification := range snapshot.Notifications {
		changed[allID(notification.Repo, "notif:"+notification.ID)] = notification.UpdatedAt
	}
	for _, notification := range digest.Notifications {
		out["notif "+notification.ID] = changed[notification.ID]
	}
	for _, about := range digest.ToSummarize {
		out["open "+about.ID] = factOfAbout(about)
	}
	return out
}

// weigh is how much one fact's change counts toward driftThreshold. A fact
// is new when the briefing had none, gone when the snapshot has none, and
// otherwise changed from was to is. What asks something of the viewer weighs
// the whole threshold. What only makes the briefing a little older weighs 1,
// and takes many to add up.
func weigh(kind, was, is string, isNew, gone bool) int {
	switch kind {
	case "review":
		// A review asked of the viewer by name. One no longer asked leaves a
		// line of the briefing behind.
		if gone {
			return 2
		}
		return driftThreshold
	case "notif":
		if gone {
			return 0
		}
		return driftThreshold
	case "mine.failed":
		if gone {
			return 3
		}
		// Fewer of the same checks failing is not news. Another one is.
		before := strings.Split(was, "\n")
		for _, name := range strings.Split(is, "\n") {
			if isNew || !contains(before, name) {
				return driftThreshold
			}
		}
		return 3
	case "mine.review":
		switch {
		case gone:
			return 2
		case is == "CHANGES_REQUESTED":
			return driftThreshold
		case is == "APPROVED":
			return 5
		}
		return 2
	case "mine.conflicts":
		if gone {
			return 2
		}
		return driftThreshold
	case "mine.threads":
		before, _ := strconv.Atoi(was)
		if now, _ := strconv.Atoi(is); now > before {
			return 5
		}
		return 1
	case "mine":
		// The viewer knows they opened one. One merged or closed leaves the
		// briefing talking about it.
		if gone {
			return 3
		}
		return 1
	case "wide":
		if gone {
			return 2
		}
		return 5
	case "team":
		if gone {
			return 1
		}
		return 3
	case "touching":
		if gone {
			return 0
		}
		return 2
	case "release":
		return 2
	case "open":
		// One that closed without merging; a merged one counts as "merged".
		if gone {
			return 0
		}
		return 1
	case "merged":
		// One that left the window of merged pull requests is no change.
		if gone {
			return 0
		}
		return 1
	}
	return 0
}

// change is one fact that differs between a briefing's facts and a snapshot's.
type change struct {
	key    string
	weight int
	// is is the fact's value now, "" when it is gone.
	is          string
	isNew, gone bool
}

// changesSince are the facts that differ and weigh something, the heaviest
// first.
func changesSince(then, now facts) []change {
	var changes []change
	weighed := func(key string, isNew, gone bool) {
		kind, id, _ := strings.Cut(key, " ")
		// A pull request of the viewer's that is gone took its parts with it.
		if _, open := now["mine "+id]; gone && strings.HasPrefix(kind, "mine.") && !open {
			return
		}
		if weight := weigh(kind, then[key], now[key], isNew, gone); weight > 0 {
			changes = append(changes, change{key, weight, now[key], isNew, gone})
		}
	}
	for key, is := range now {
		if was, had := then[key]; !had {
			weighed(key, true, false)
		} else if was != is {
			weighed(key, false, false)
		}
	}
	for key := range then {
		if _, has := now[key]; !has {
			weighed(key, false, true)
		}
	}
	sort.Slice(changes, func(a, b int) bool {
		if changes[a].weight != changes[b].weight {
			return changes[a].weight > changes[b].weight
		}
		return changes[a].key < changes[b].key
	})
	return changes
}

// drift is how far now has moved from the facts a briefing was written
// from, and the heaviest changes first, for the line that says why a
// briefing was started.
func drift(then, now facts) (int, []string) {
	total := 0
	var heaviest []string
	for _, change := range changesSince(then, now) {
		total += change.weight
		if len(heaviest) < 3 {
			heaviest = append(heaviest, change.key)
		}
	}
	return total, heaviest
}

// saidAtMost is how many changes the page is told in words. The rest are
// counted.
const saidAtMost = 3

// refOf is how a line names the pull request a fact is about: #12 on a
// repository's page, owner/name#12 across repositories, which is also what
// the page turns into a link. It is "" for an id that is not a pull request.
func refOf(id string) string {
	repo, rest, across := strings.Cut(id, "|")
	if !across {
		repo, rest = "", id
	}
	number, isPR := strings.CutPrefix(rest, "pr:")
	if !isPR {
		return ""
	}
	return repo + "#" + number
}

// say words the changes for the reader, the heaviest first and saidAtMost of
// them. count is how many things changed, and more how many of them the
// words leave out. Kinds that come many
// at a time are said once with their number. A pull request of the viewer's
// that merged is said once, though it is two facts.
func say(changes []change) (said []string, count, more int) {
	merged := map[string]bool{}
	for _, change := range changes {
		if kind, id, _ := strings.Cut(change.key, " "); kind == "merged" && change.isNew {
			merged[id] = true
		}
	}
	mineMerged := map[string]bool{}
	for _, change := range changes {
		if kind, id, _ := strings.Cut(change.key, " "); kind == "mine" && change.gone && merged[id] {
			mineMerged[id] = true
		}
	}
	counted := map[string]int{}
	for _, change := range changes {
		if kind, id, _ := strings.Cut(change.key, " "); kind == "notif" || kind == "open" || kind == "team" || (kind == "merged" && !mineMerged[id]) {
			counted[kind]++
		}
	}
	plural := func(n int, one, many string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.Itoa(n) + " " + many
	}
	add := func(covers int, words string) {
		count += covers
		if words == "" || len(said) >= saidAtMost {
			more += covers
			return
		}
		said = append(said, words)
	}
	for _, change := range changes {
		kind, id, _ := strings.Cut(change.key, " ")
		ref := refOf(id)
		if kind == "notif" || kind == "open" || kind == "team" || kind == "merged" {
			// Said once, where the first of its kind comes.
			n := counted[kind]
			if n == 0 || (kind == "merged" && mineMerged[id]) {
				continue
			}
			counted[kind] = 0
			switch kind {
			case "notif":
				add(n, plural(n, "notification about you", "notifications about you"))
			case "open":
				add(n, plural(n, "pull request opened or changed", "pull requests opened or changed"))
			case "team":
				add(n, plural(n, "change to what your team is asked to review", "changes to what your team is asked to review"))
			case "merged":
				add(n, plural(n, "pull request merged", "pull requests merged"))
			}
			continue
		}
		words := ""
		switch kind {
		case "review":
			words = "your review asked on " + ref
			if change.gone {
				words = "your review no longer asked on " + ref
			}
		case "mine":
			switch {
			case mineMerged[id]:
				words = ref + " merged"
			case change.gone:
				words = ref + " merged or closed"
			default:
				words = "you opened " + ref
			}
		case "mine.failed":
			words = "checks failing on " + ref
			if change.gone {
				words = "no checks failing on " + ref
			}
		case "mine.review":
			switch {
			case change.is == "APPROVED":
				words = ref + " approved"
			case change.is == "CHANGES_REQUESTED":
				words = "changes requested on " + ref
			default:
				words = "review changed on " + ref
			}
		case "mine.conflicts":
			words = ref + " has conflicts"
			if change.gone {
				words = "conflicts gone on " + ref
			}
		case "mine.threads":
			words = "review threads changed on " + ref
		case "wide":
			words = id + " failing on several pull requests"
			if change.gone {
				words = id + " no longer failing widely"
			}
		case "touching":
			words = ref + " touches your files"
		case "release":
			words = "release " + change.is
			if change.gone {
				words = "the latest release is gone"
			}
		}
		add(1, words)
	}
	return said, count, more
}

// readBriefed is the facts saved in the store under name, or nil when there
// are none this version can compare.
func readBriefed(store *Store, name string) *briefed {
	raw, err := os.ReadFile(store.path(name))
	if err != nil {
		return nil
	}
	var saved briefed
	if json.Unmarshal(raw, &saved) != nil || saved.Version != factsVersion {
		return nil
	}
	return &saved
}

// saveBriefed keeps the facts beside the briefing written at writtenAt.
func saveBriefed(store *Store, name, writtenAt, viewer string, now facts) error {
	raw, err := json.Marshal(briefed{Version: factsVersion, Briefing: writtenAt, Viewer: viewer, Facts: now})
	if err != nil {
		return err
	}
	return store.write(name, raw)
}
