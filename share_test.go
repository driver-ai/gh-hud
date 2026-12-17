package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func no() *bool { no := false; return &no }

// sharedOf is a walkthrough of the invoice pull request, saved and marked
// as the agent's own is.
func sharedOf(t *testing.T) (storedWalkthrough, *Pull) {
	t.Helper()
	pull := invoicePull()
	pull.Repo, pull.Base = "acme/billing", "main"
	tour := tourOf()
	tour.Scenes[0].Title = "A failed payment now offers a retry, as @dana asked in #12"
	tour.Scenes[0].Ask = "Should <RetryButton> show for a {refunded} invoice?"
	tour.Scenes[1].InDescription = no()
	tour.Scenes[1].Files = []string{"jobs/old_retry.py"}
	problems, checks := checkWalkthrough(tour, pull)
	if len(problems) > 0 {
		t.Fatalf("problems: %q", problems)
	}
	walk := storedWalkthrough{WrittenAt: "2026-03-04T09:30:00.123456Z", Viewer: "ada", Number: pull.Number, HeadSHA: pull.HeadSHA, Tour: tour, Checks: checks}
	walk.mark(pull)
	return walk, pull
}

func TestSharedWalkthroughComesBackWhole(t *testing.T) {
	walk, _ := sharedOf(t)
	body, err := shareBody(walk)
	if err != nil {
		t.Fatal(err)
	}
	back, err := unpackWalkthrough("Some words before.\r\n" + strings.ReplaceAll(body, "\n", "\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(walk)
	got, _ := json.Marshal(back)
	if string(got) != string(want) {
		t.Errorf("came back changed:\n got %s\nwant %s", got, want)
	}
	// What says when it is out of date is all there.
	if back.HeadSHA != "abc" || back.Base != "main" || back.WrittenAt != walk.WrittenAt || back.Viewer != "ada" || back.Repo != "acme/billing" || back.Diff == "" || len(back.Files) != 2 {
		t.Errorf("marks: %+v", back)
	}
}

func TestSharedCommentListsQuestionsAsRanked(t *testing.T) {
	walk, _ := sharedOf(t)
	walk.Tour.Scenes[2].Ask = "Is five attempts enough?"
	walk.Tour.Decide = []int{3, 1}
	body, err := shareBody(walk)
	if err != nil {
		t.Fatal(err)
	}
	if want := "**To decide**\n- Is five attempts enough? _(scene 3)_\n- Should &lt;RetryButton>"; !strings.Contains(body, want) {
		t.Errorf("the comment does not say %q:\n%s", want, body)
	}
}

func TestSharedCommentReadsWithoutGhHud(t *testing.T) {
	walk, _ := sharedOf(t)
	body, err := shareBody(walk)
	if err != nil {
		t.Fatal(err)
	}
	readable, _, _ := strings.Cut(body, shareMark)
	for _, want := range []string{
		"### Walkthrough: A failed payment can be retried",
		"2. **A failed payment now offers a retry** The row has a button. _Not in the description._",
		"**To decide**\n- Should &lt;RetryButton> show for a refunded invoice? _(scene 1)_",
		"Made by ada's agent with gh hud on 4 March 2026 at 09:30 UTC, from commit abc into `main`.",
	} {
		if !strings.Contains(readable, want) {
			t.Errorf("the comment does not say %q:\n%s", want, readable)
		}
	}
	// Nobody is notified and no issue is linked by a walkthrough's wording.
	if strings.Contains(readable, "@dana") || strings.Contains(readable, "#12") {
		t.Errorf("the comment names an account or an issue:\n%s", readable)
	}
	if len(body) > commentRoom {
		t.Errorf("%d characters", len(body))
	}
}

func TestSharedCommentKeepsItsTitlesWhenItIsLong(t *testing.T) {
	walk, _ := sharedOf(t)
	full, _ := commentFor(walk, true)
	short, _ := commentFor(walk, false)
	if len(short) >= len(full) || strings.Contains(short, "The row has a button.") || !strings.Contains(short, "1. **A failed payment") {
		t.Errorf("short form:\n%s", short)
	}
	if _, err := unpackWalkthrough(short); err != nil {
		t.Error(err)
	}
}

func TestCommentsThatAreNotWalkthroughs(t *testing.T) {
	for _, body := range []string{
		"Looks good to me.",
		shareMark + "\nnot base64 at all\n" + shareEnd,
		shareMark + "\nH4sIAAAAAAAA",
		shareMark + "\nH4sIAAAAAAAAA6tWKlOyMqwFAHlqgE8IAAAA\n" + shareEnd, // {"v":1} and nothing else
	} {
		if _, err := unpackWalkthrough(body); err == nil {
			t.Errorf("read a walkthrough out of %q", body)
		}
	}
}

func TestWhoseSharedWalkthroughIsShown(t *testing.T) {
	for _, c := range []struct {
		user, assoc string
		want        bool
	}{
		{"dana", "MEMBER", true}, {"dana", "OWNER", true}, {"dana", "COLLABORATOR", true},
		{"stranger", "NONE", false}, {"stranger", "CONTRIBUTOR", false}, {"ada", "NONE", true},
	} {
		if got := trustedShare(sharedComment{User: c.user, Assoc: c.assoc}, "ada"); got != c.want {
			t.Errorf("%s (%s): %v", c.user, c.assoc, got)
		}
	}
}

func TestWhatChangedSinceAWalkthroughWasMade(t *testing.T) {
	walk, pull := sharedOf(t)
	if since := compareSince(&walk, pull); since.Moved {
		t.Errorf("nothing moved: %+v", since)
	}

	// A rebase: another head commit, other line numbers and context, the
	// same changes.
	rebased := *pull
	rebased.HeadSHA = "def"
	rebased.Files = parseDiff(strings.ReplaceAll(strings.ReplaceAll(sampleDiff, "@@ -1,", "@@ -41,"), "+1,", "+41,"))
	if since := compareSince(&walk, &rebased); !since.Moved || !since.Known || !since.Same || len(since.Scenes) != 0 {
		t.Errorf("rebased: %+v", since)
	}

	// A commit that changes one file a scene was drawn from.
	pushed := *pull
	pushed.HeadSHA = "def"
	pushed.Files = parseDiff(strings.Replace(sampleDiff, "+    <span>Payment failed</span>", "+    <span>Payment did not go through</span>", 1))
	since := compareSince(&walk, &pushed)
	if !since.Moved || since.Same || len(since.Files) != 1 || !strings.HasSuffix(since.Files[0], "invoices/row.tsx") {
		t.Fatalf("pushed: %+v", since)
	}
	// Every scene but the second was drawn from that file.
	if got, _ := json.Marshal(since.Scenes); string(got) != "[1,3,4,5]" {
		t.Errorf("scenes: %s", got)
	}

	// A file a scene was drawn from is no longer in the diff.
	dropped := *pull
	dropped.HeadSHA, dropped.Files = "def", nil
	for _, file := range pull.Files {
		if file.Path != "jobs/old_retry.py" {
			dropped.Files = append(dropped.Files, file)
		}
	}
	if since := compareSince(&walk, &dropped); since.Same || len(since.Scenes) != 1 || since.Scenes[0] != 2 {
		t.Errorf("dropped: %+v", since)
	}

	// Pointed at another branch with the head where it was.
	retargeted := *pull
	retargeted.Base = "release"
	if since := compareSince(&walk, &retargeted); !since.Moved || since.Base != "main" || !since.Same {
		t.Errorf("retargeted: %+v", since)
	}

	// One made before walkthroughs were marked only knows its commit.
	old := walk
	old.Diff, old.Files, old.Base = "", nil, ""
	if since := compareSince(&old, &pushed); !since.Moved || since.Known {
		t.Errorf("unmarked: %+v", since)
	}
}

func TestASharedWalkthroughIsCheckedHere(t *testing.T) {
	walk, pull := sharedOf(t)
	// Counts that arrive with it are not believed at the commit it was made from.
	walk.Checks[0].Found, walk.Checks[0].Missing = 99, nil
	if !drawable(&walk, pull) || walk.Checks[0].Found == 99 {
		t.Errorf("not counted again: %+v", walk.Checks[0])
	}
	// One the page could not draw is not shown.
	broken := walk
	broken.Tour.Scenes = append([]sceneInput{}, walk.Tour.Scenes...)
	broken.Tour.Scenes[0].Picture = map[string]any{"type": "hologram"}
	if drawable(&broken, pull) {
		t.Error("a picture the page cannot draw was let through")
	}
	// The description was edited and its screenshot is gone: the page says so.
	shown := walk
	shown.Tour.Scenes = append([]sceneInput{}, walk.Tour.Scenes...)
	shown.Tour.Scenes[0].Picture = map[string]any{"type": "screenshot", "image": "0a1b2c3d"}
	if !drawable(&shown, pull) {
		t.Error("a walkthrough was dropped for a screenshot no longer in the description")
	}
	// At a later commit a file it names may be gone: that is for the page to say.
	later := *pull
	later.HeadSHA = "def"
	later.Files = nil
	for _, file := range pull.Files {
		if file.Path != "jobs/old_retry.py" {
			later.Files = append(later.Files, file)
		}
	}
	if !drawable(&walk, &later) {
		t.Error("a walkthrough of an earlier commit was dropped for naming a file that is gone")
	}
}
