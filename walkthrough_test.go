package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func invoicePull() *Pull {
	return &Pull{Number: 7, Viewer: "ada", HeadSHA: "abc", Body: "Adds a retry button. It retries up to three times.", Files: parseDiff(sampleDiff)}
}

func yes() *bool { yes := true; return &yes }

func sceneWith(picture string) sceneInput {
	var parsed any
	if err := json.Unmarshal([]byte(picture), &parsed); err != nil {
		panic(err)
	}
	return sceneInput{Group: "see", Title: "A failed payment now offers a retry", Short: "Failed rows offer a retry", Say: "The row has a button.",
		InDescription: yes(), Files: []string{"invoices/row.tsx"}, Picture: parsed, Notes: []string{"**One.** A note."}}
}

func tourOf(scenes ...sceneInput) walkthroughInput {
	for len(scenes) < 5 {
		scenes = append(scenes, sceneWith(`{"type":"facts","items":[{"label":"Attempts","value":"5"},{"label":"Wait","value":"1 min"}]}`))
	}
	return walkthroughInput{Kind: "Frontend", Headline: "A failed payment can be retried", Lede: "It adds a button.", Scenes: scenes}
}

func TestQuotedStringsAreLookedForInTheDiff(t *testing.T) {
	scene := sceneWith(`[
		{"type":"wording","rows":[
			{"when":"It failed","file":"invoices/row.tsx","pin":1,"says":["{the customer}","Payment failed",{"text":"Retry payment","as":"button"}]},
			{"when":"It worked","file":"invoices/row.tsx","says":["{the customer}","Payment received"]}]},
		{"type":"renames","pairs":[["Payment Failed","Payment failed"],["Payment failed","Payment Failed"]]},
		{"type":"claims","rows":[{"says":"retries up to three times","does":"` + "`MAX`" + ` was 3 and the file is gone.","file":"jobs/old_retry.py"},
			{"says":"retries forever","does":"Nothing does."}]},
		{"type":"code","file":"app/invoices/row.tsx","lines":[" return (","-    <span>Payment Failed</span>","+    <span>Payment succeeded</span>"," …"]}
	]`)
	problems, checks := checkWalkthrough(tourOf(scene), invoicePull())
	if len(problems) > 0 {
		t.Fatalf("problems: %q", problems)
	}
	got := checks[0]
	// Not in the diff: a status nobody wrote, a rename the wrong way round
	// (both halves), a claim the description does not make, a code line.
	want := []string{"Payment received", "Payment failed", "Payment Failed", "retries forever", "<span>Payment succeeded</span>"}
	if strings.Join(got.Missing, "|") != strings.Join(want, "|") {
		t.Errorf("missing:\n got %q\nwant %q", got.Missing, want)
	}
	if got.MadeUp != 2 || got.Quoted != got.Found+len(want) || got.Found != 10 {
		t.Errorf("counted %+v", got)
	}
}

func TestBracesMarkOnlyThePartThatIsNotSource(t *testing.T) {
	scene := sceneWith(`{"type":"wording","rows":[{"when":"It failed","file":"invoices/row.tsx","says":[
		"{how many} Payment failed","Payment failed{}Retry payment","{Nothing here is} Payment refunded"]}]}`)
	_, checks := checkWalkthrough(tourOf(scene), invoicePull())
	if got := checks[0]; got.Quoted != 3 || got.Found != 2 || len(got.Missing) != 1 || got.Missing[0] != "Nothing here is Payment refunded" {
		t.Errorf("counted %+v", got)
	}
}

func TestWalkthroughThePageCannotDrawIsRefused(t *testing.T) {
	bad := sceneWith(`{"type":"flow","rows":[[{"id":"a","title":"Button","to":["b"]}]]}`)
	bad.Files = []string{"nowhere/else.ts"}
	bad.Notes = []string{"No bold lead."}
	bad.InDescription = nil
	pinned := sceneWith(`{"type":"table","pin":2,"columns":["When","Now"],"rows":[["Paid"]]}`)
	unknown := sceneWith(`{"type":"hologram"}`)
	problems, _ := checkWalkthrough(tourOf(bad, pinned, unknown), invoicePull())
	for _, want := range []string{
		`scene 1: "inDescription" is true or false`,
		`scene 1: "files" entry "nowhere/else.ts" matches no path in the diff`,
		"scene 1: each note is a string that starts with a **bold lead.**",
		`scene 1 flow: an arrow points at "b", which is not a node id`,
		"scene 2 table: every row needs one cell per column",
		"scene 2 table: pin 2 has no note to point at (this scene has 1 notes)",
		`scene 3: unknown picture type "hologram". Use one of: beforeAfter, block, claims, code, facts, flow, renames, screenshot, steps, table, timeline, wording`,
	} {
		found := false
		for _, problem := range problems {
			found = found || problem == want
		}
		if !found {
			t.Errorf("missing problem %q in:\n%s", want, strings.Join(problems, "\n"))
		}
	}
	if len(problems) != 7 {
		t.Errorf("%d problems:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

// Lines worth reading closely are shown, not only written about, and the
// ones to look at first are lines of the picture.
func TestCriticalCodeIsShown(t *testing.T) {
	const snippet = `{"type":"code","file":"app/invoices/row.tsx","lines":[" return (","+    <span>Payment failed</span>"]`
	for _, test := range []struct{ picture, want string }{
		{`{"type":"table","columns":["When","Now"],"rows":[["Paid","409"]]}`, `scene 1: a "read" scene includes a code picture with the lines to read`},
		{snippet + `,"look":[3]}`, `scene 1 code: "look" has 3, and there are 2 lines`},
		{snippet + `,"look":[]}`, `scene 1 code: "look" lists 1 to 4 of the lines, counting from 1`},
		{snippet + `,"look":[2]}`, ""},
		{`[{"type":"facts","items":[{"label":"a","value":"1"},{"label":"b","value":"2"}]},{"type":"beforeAfter","before":{"picture":` + snippet + `}},"after":{"picture":` + snippet + `}}}]`, ""},
		{`{"type":"claims","rows":[{"says":"retries up to three times","does":"Nothing does."}]}`, ""},
	} {
		scene := sceneWith(test.picture)
		scene.Group = "read"
		problems, _ := checkWalkthrough(tourOf(scene), invoicePull())
		if got := strings.Join(problems, "\n"); got != test.want {
			t.Errorf("%s:\n got %q\nwant %q", test.picture, got, test.want)
		}
	}
}

func TestQuestionsAreRanked(t *testing.T) {
	tour := tourOf()
	for _, index := range []int{0, 2, 3} {
		tour.Scenes[index].Ask = "Is this meant?"
	}
	const want = `walkthrough: "decide" ranks every scene with an "ask" once, the question that matters most first. They are: 1, 3, 4`
	for _, test := range []struct {
		decide []int
		ok     bool
	}{{[]int{4, 1, 3}, true}, {nil, false}, {[]int{4, 1}, false}, {[]int{4, 1, 2}, false}, {[]int{4, 1, 3, 3}, false}, {[]int{4, 9, 1, 3}, false}} {
		tour.Decide = test.decide
		problems, _ := checkWalkthrough(tour, invoicePull())
		if test.ok != (len(problems) == 0) || (!test.ok && problems[0] != want) {
			t.Errorf("%v: %q", test.decide, problems)
		}
	}
	// One that was ranked in part still gives every question.
	tour.Decide = []int{4, 9, 4}
	if got := tour.decisions(); len(got) != 3 || got[0] != 3 || got[1] != 0 || got[2] != 2 {
		t.Errorf("decisions %v", got)
	}
}

// The example the agent is shown must itself be one the page can draw, with
// every picture type in it but a screenshot, which only a real one has.
func TestExampleIsAWalkthroughThePageCanDraw(t *testing.T) {
	var example walkthroughInput
	if err := json.Unmarshal([]byte(walkthroughExample), &example); err != nil {
		t.Fatal(err)
	}
	pull := &Pull{}
	for _, scene := range example.Scenes {
		for _, name := range scene.Files {
			pull.Files = append(pull.Files, pullFile{Path: name})
		}
	}
	problems, _ := checkWalkthrough(example, pull)
	if len(problems) > 0 {
		t.Errorf("the example has problems:\n%s", strings.Join(problems, "\n"))
	}
	for kind := range pictureTypes {
		if kind != "screenshot" && !strings.Contains(walkthroughExample, `"type": "`+kind+`"`) {
			t.Errorf("the example has no %s picture", kind)
		}
	}
}

// Wording is looked for in the file its row names, so the file shown beside
// it is right as well.
func TestWordingIsLookedForInItsFile(t *testing.T) {
	pull := &Pull{Files: []pullFile{
		{Path: "web/row.tsx", Hunks: []pullHunk{{Lines: [][2]string{{"+", "<b>Payment failed</b>"}, {"-", "<b>Payment Failed</b>"}}}}},
		{Path: "web/toast.tsx", Hunks: []pullHunk{{Lines: [][2]string{{"+", "title: 'Retrying payment'"}}}}},
	}}
	scene := sceneWith(`{"type":"wording","rows":[{"when":"It failed","file":"row.tsx","says":["Payment failed","Payment Failed","Retrying payment"]}]}`)
	scene.Files = []string{"row.tsx"}
	tour := tourOf(scene)
	for index := range tour.Scenes {
		tour.Scenes[index].Files = []string{"row.tsx"}
	}
	problems, checks := checkWalkthrough(tour, pull)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if got := checks[0]; got.Found != 1 || strings.Join(got.Missing, "|") != "Payment Failed|Retrying payment" {
		t.Errorf("counted %+v", got)
	}

	for picture, want := range map[string]string{
		`{"type":"wording","rows":[{"when":"It failed","file":"nowhere.tsx","says":["Payment failed"]}]}`:                   `"file" "nowhere.tsx" matches no path in the diff`,
		`{"type":"wording","rows":[{"when":"It failed","file":"row.tsx","says":[{"text":"Payment failed","as":"toast"}]}]}`: `unknown "as" "toast"`,
		`{"type":"wording","rows":[{"when":"It failed","file":"row.tsx","says":[]}]}`:                                       "give 1 to 8 strings",
		`{"type":"screenshot","image":"0a1b2c3d"}`:                                                                          notAScreenshot,
		`{"type":"screen","parts":[]}`: `unknown picture type "screen"`,
	} {
		if problems, _ := checkWalkthrough(tourOf(sceneWith(picture)), pull); !strings.Contains(strings.Join(problems, "\n"), want) {
			t.Errorf("%s: no problem %q in %q", picture, want, problems)
		}
	}
	pull.Body = "![the list](https://github.com/user-attachments/assets/" + listShot + ")"
	if problems, _ := checkWalkthrough(tourOf(sceneWith(`{"type":"screenshot","image":"0a1b2c3d"}`)), pull); strings.Contains(strings.Join(problems, "\n"), notAScreenshot) {
		t.Errorf("a screenshot in the description was refused: %q", problems)
	}
}

func TestSaveWalkthrough(t *testing.T) {
	store := &Store{dir: t.TempDir()}
	pull := invoicePull()
	if _, err := saveWalkthrough(store, pull, tourOf(sceneWith(`{"type":"hologram"}`))); err == nil || !strings.Contains(err.Error(), "unknown picture type") {
		t.Fatalf("a walkthrough that cannot be drawn was saved: %v", err)
	}
	if store.walkthroughAt() != "" {
		t.Fatal("a refused walkthrough was written")
	}
	saved, err := saveWalkthrough(store, pull, tourOf(sceneWith(`{"type":"wording","rows":[{"when":"It worked","file":"invoices/row.tsx","says":["Payment refunded"]}]}`)))
	if err != nil || !saved.Saved || len(saved.Missing) != 1 || saved.Missing[0] != `scene 1: "Payment refunded"` {
		t.Fatalf("saved %+v, %v", saved, err)
	}
	var stored storedWalkthrough
	if err := json.Unmarshal(store.read("walkthrough.json", ""), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Viewer != "ada" || stored.HeadSHA != "abc" || stored.Saves != 1 || len(stored.Checks) != 5 {
		t.Errorf("stored %+v", stored)
	}
	if progress := store.progress(); progress.Saves != 1 || progress.Refused != 1 {
		t.Errorf("progress %+v", progress)
	}
}
