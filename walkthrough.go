package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// A walkthrough is a short series of scenes, each one sentence and one
// picture, that shows a reviewer what a large pull request changes without
// their reading it line by line. An agent writes it as data and the page
// draws it from a fixed set of picture types: the agent never writes HTML.
//
// The agent is held to the diff in two ways. The structure is checked, so
// the page can draw what it is given. And every string a picture presents as
// taken from the code (interface wording, code lines, old and new names, what
// the description says) is looked for in the diff, and wording in the file it
// is said to be in. A part that is not source text, such as a value filled in
// at run time, the agent marks with {braces}; the page counts what was found
// and lists what was not, beside the scene.
//
// No picture draws a screen. Its words can be checked against the code but
// its layout and colours cannot, and a drawing that is wrong about those
// misleads. What an interface looks like comes from the author's own
// screenshots (see pullimage.go).

// walkthroughBrief is what the agent is asked to do, and walkthroughExample
// a whole walkthrough of an invented pull request that uses every picture.
//
//go:embed walkthrough/brief.md
var walkthroughBrief string

//go:embed walkthrough/example.json
var walkthroughExample string

type sceneInput struct {
	Group         string   `json:"group" jsonschema:"see (what a user would see), wired (how it is wired) or read (worth reading closely)"`
	Title         string   `json:"title" jsonschema:"a plain sentence saying what changed, at most 90 characters"`
	Short         string   `json:"short" jsonschema:"the title cut down for a side list, at most 44 characters"`
	Say           string   `json:"say" jsonschema:"one sentence that adds what the title leaves out, at most 180 characters"`
	InDescription *bool    `json:"inDescription" jsonschema:"false when the author's own summary does not mention what this scene shows"`
	Files         []string `json:"files" jsonschema:"the files this scene was drawn from, each a path in the diff or the end of one"`
	Picture       any      `json:"picture" jsonschema:"one picture, or a list of two; a read scene includes the code; the picture types are in your instructions"`
	Notes         []string `json:"notes,omitempty" jsonschema:"up to 2, each starting with a **bold lead.** and at most 150 characters"`
	Ask           string   `json:"ask,omitempty" jsonschema:"one question for the reviewer to decide or put to the author, at most 150 characters"`
}

type walkthroughInput struct {
	Kind     string       `json:"kind" jsonschema:"Frontend, Backend or Full stack"`
	Headline string       `json:"headline" jsonschema:"one sentence for the whole pull request, at most 90 characters"`
	Lede     string       `json:"lede" jsonschema:"one or two sentences on what it does, at most 220 characters"`
	Scenes   []sceneInput `json:"scenes" jsonschema:"4 to 10 scenes, in the order a reviewer should meet them"`
	Decide   []int        `json:"decide,omitempty" jsonschema:"the numbers of the scenes with an ask, counting from 1, the question that matters most first; needed when there are two or more"`
}

// decisions are the indexes of the scenes that ask something, in the order
// the agent ranked them. Any it did not rank come last, as they stand.
func (in walkthroughInput) decisions() []int {
	var order []int
	taken := map[int]bool{}
	add := func(index int) {
		if index >= 0 && index < len(in.Scenes) && in.Scenes[index].Ask != "" && !taken[index] {
			taken[index] = true
			order = append(order, index)
		}
	}
	for _, number := range in.Decide {
		add(number - 1)
	}
	for index := range in.Scenes {
		add(index)
	}
	return order
}

// sceneCheck is what gh hud counted for one scene: the strings it presents
// as quoted, how many of them are in the diff, and the ones that are not.
type sceneCheck struct {
	Quoted  int      `json:"quoted"`
	Found   int      `json:"found"`
	MadeUp  int      `json:"madeUp"`
	Missing []string `json:"missing"`
}

// storedWalkthrough is the file the page reads. HeadSHA is the commit the
// diff it was checked against ends at, so the page can say when the pull
// request has moved on. Saves counts how often the agent saved it this run.
//
// Viewer is the account whose agent made it. Base, Diff and Files are what
// a later state of the pull request is compared with (see share.go).
type storedWalkthrough struct {
	WrittenAt string            `json:"writtenAt"`
	Viewer    string            `json:"viewer"`
	Repo      string            `json:"repo,omitempty"`
	Number    int               `json:"number"`
	HeadSHA   string            `json:"headSha"`
	Base      string            `json:"base,omitempty"`
	Diff      string            `json:"diff,omitempty"`
	Files     map[string]string `json:"files,omitempty"`
	Saves     int               `json:"saves,omitempty"`
	Tour      walkthroughInput  `json:"tour"`
	Checks    []sceneCheck      `json:"checks"`
}

type walkthroughSaved struct {
	Saved   bool     `json:"saved"`
	Quoted  int      `json:"quotedStrings"`
	Found   int      `json:"foundInTheDiff"`
	MadeUp  int      `json:"markedAsMadeUp"`
	Missing []string `json:"notFound"`
	Next    string   `json:"next"`
}

// walkProgress is what the MCP server notes as the agent works, for the
// page that waits on it: the two are separate processes that meet in the
// pull request's folder.
type walkProgress struct {
	// Read is when the agent asked for the pull request.
	Read string `json:"read,omitempty"`
	// Saves counts the walkthroughs it has saved, and Refused the ones the
	// page could not have drawn, which were turned away.
	Saves   int `json:"saves,omitempty"`
	Refused int `json:"refused,omitempty"`
}

func (s *Store) progress() walkProgress {
	var progress walkProgress
	_ = json.Unmarshal(s.read("progress.json", "{}"), &progress)
	return progress
}

func (s *Store) noteProgress(change func(*walkProgress)) {
	progress := s.progress()
	change(&progress)
	if raw, err := json.Marshal(progress); err == nil {
		_ = s.write("progress.json", raw)
	}
}

// walkthroughAt is when the agent last saved a walkthrough, or "".
func (s *Store) walkthroughAt() string {
	var stored struct {
		WrittenAt string `json:"writtenAt"`
	}
	_ = json.Unmarshal(s.read("walkthrough.json", "{}"), &stored)
	return stored.WrittenAt
}

// viewersWalkthrough is the saved walkthrough if it was written for the
// account gh signs in with now, and "{}" otherwise.
func (s *Store) viewersWalkthrough(ctx context.Context) []byte {
	raw := s.read("walkthrough.json", "")
	var stored struct {
		Viewer string `json:"viewer"`
	}
	if json.Unmarshal(raw, &stored) != nil || !isViewer(ctx, stored.Viewer) {
		return []byte("{}")
	}
	return raw
}

var (
	pictureTypes = map[string]bool{"wording": true, "screenshot": true, "beforeAfter": true, "code": true, "block": true, "table": true, "flow": true, "timeline": true, "facts": true, "claims": true, "renames": true, "steps": true}
	wordingKinds = map[string]bool{"": true, "heading": true, "text": true, "button": true, "link": true, "label": true, "placeholder": true}
	sceneGroups  = map[string]bool{"see": true, "wired": true, "read": true}
	nodeStates   = map[string]bool{"": true, "new": true, "changed": true, "removed": true, "warn": true}
)

func names(set map[string]bool) string {
	out := make([]string, 0, len(set))
	for name := range set {
		if name != "" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// Source writes some characters in ways a reader never sees: an entity in
// markup, an escape in a string, a space JSX needs spelled out. A quoted
// string matches the source whichever way either is written.
var sourceSpelling = strings.NewReplacer(
	"&apos;", "'", "&#39;", "'", "&quot;", `"`, "&amp;", "&", "&hellip;", "…", "&rarr;", "→", "&mdash;", "—", "&ndash;", "–", "&nbsp;", " ", "&lt;", "<", "&gt;", ">",
	"{' '}", " ", `{" "}`, " ", `…`, "…", `\'`, "'", "’", "'", "‘", "'", "“", `"`, "”", `"`,
)

func normal(text string) string {
	return strings.Join(strings.Fields(sourceSpelling.Replace(text)), " ")
}

var (
	braced   = regexp.MustCompile(`\{[^{}]*\}`)
	ticked   = regexp.MustCompile("`([^`]+)`")
	hasWord  = regexp.MustCompile(`[A-Za-z]`)
	anyBrace = regexp.MustCompile(`[{}]`)
)

// checker reads one walkthrough against one pull request.
type checker struct {
	paths []string
	// fresh is what the pull request leaves in place: added and unchanged
	// lines. old is what it took away or left. all is every line and path.
	fresh, old, all, description string
	// left is fresh file by file, and images the screenshots to choose from.
	left     map[string]string
	images   map[string]bool
	problems []string
	scenes   []sceneCheck
	scene    *sceneCheck
}

func newChecker(pull *Pull) *checker {
	var added, removed, kept []string
	c := &checker{description: normal(pull.Body), left: map[string]string{}, images: map[string]bool{}}
	for _, image := range pullImages(pull.Body) {
		c.images[image.ID] = true
	}
	for _, file := range pull.Files {
		c.paths = append(c.paths, file.Path)
		var left []string
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				if line[0] != "-" {
					left = append(left, line[1])
				}
				switch line[0] {
				case "+":
					added = append(added, line[1])
				case "-":
					removed = append(removed, line[1])
				default:
					kept = append(kept, line[1])
				}
			}
		}
		c.left[file.Path] = normal(strings.Join(left, " "))
	}
	plus, minus, same := normal(strings.Join(added, " ")), normal(strings.Join(removed, " ")), normal(strings.Join(kept, " "))
	c.fresh = plus + " " + same
	c.old = minus + " " + same
	c.all = c.fresh + " " + minus + " " + strings.Join(c.paths, " ")
	return c
}

func (c *checker) problem(where, format string, args ...any) {
	c.problems = append(c.problems, where+": "+fmt.Sprintf(format, args...))
}

// quoted counts a string a picture presents as taken from the pull request.
// Braces mark the parts that are not, and a string that is nothing else is
// counted as made up. The rest must be in the text named: the lines the pull
// request leaves, the lines it removes, any line, or the description.
func (c *checker) quoted(value any, in string) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return
	}
	var parts []string
	for _, part := range braced.Split(text, -1) {
		if part = normal(part); utf8.RuneCountInString(part) >= 3 && hasWord.MatchString(part) {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		c.scene.MadeUp++
		return
	}
	c.scene.Quoted++
	for _, part := range parts {
		if !strings.Contains(in, part) {
			c.scene.Missing = append(c.scene.Missing, cut(anyBrace.ReplaceAllString(normal(text), ""), 110))
			return
		}
	}
	c.scene.Found++
}

// named counts a file or an identifier named in passing, which must be
// somewhere in the diff as written.
func (c *checker) named(value any) {
	text, ok := value.(string)
	if !ok || strings.TrimSpace(text) == "" {
		return
	}
	text = strings.TrimSpace(strings.Split(normal(text), " · ")[0])
	c.scene.Quoted++
	if strings.Contains(c.all, text) {
		c.scene.Found++
	} else {
		c.scene.Missing = append(c.scene.Missing, cut(text, 110))
	}
}

// ticks counts what a sentence of the agent's own puts in backticks.
func (c *checker) ticks(value any) {
	if text, ok := value.(string); ok {
		for _, found := range ticked.FindAllStringSubmatch(text, -1) {
			c.named(found[1])
		}
	}
}

func cut(text string, limit int) string {
	if runes := []rune(text); len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// text is the string at key, and a problem when it is missing or not one.
func (c *checker) text(in map[string]any, key, where string) string {
	switch value := in[key].(type) {
	case string:
		return value
	case nil:
		c.problem(where, "missing %q", key)
	default:
		c.problem(where, "%q should be a string", key)
	}
	return ""
}

func (c *checker) list(in map[string]any, key, where string) []any {
	switch value := in[key].(type) {
	case []any:
		return value
	case nil:
		c.problem(where, "missing %q", key)
	default:
		c.problem(where, "%q should be a list", key)
	}
	return nil
}

type pin struct {
	note  any
	where string
}

// wordingRow is one row of a wording picture: when something is shown, what
// it says, and the file the words are in, which is where they are looked for.
func (c *checker) wordingRow(value any, where string, pins *[]pin) {
	row, ok := value.(map[string]any)
	if !ok {
		c.problem(where, `a row is {"when": ..., "says": [ ... ], "file": ...}`)
		return
	}
	if note, ok := row["pin"]; ok {
		*pins = append(*pins, pin{note, where})
	}
	c.ticks(c.text(row, "when", where))
	file := c.text(row, "file", where)
	cited := citedPaths(c.paths, []string{file})
	if file != "" && len(cited) == 0 {
		c.problem(where, `"file" %q matches no path in the diff`, file)
	}
	var here strings.Builder
	for _, name := range cited {
		here.WriteString(c.left[name] + " ")
	}
	says := c.list(row, "says", where)
	if len(says) < 1 || len(says) > 8 {
		c.problem(where, "give 1 to 8 strings in \"says\"")
	}
	for _, value := range says {
		if said, ok := value.(map[string]any); ok {
			if as, _ := said["as"].(string); !wordingKinds[as] {
				c.problem(where, "unknown \"as\" %q. Use one of: %s", as, names(wordingKinds))
			}
			value = said["text"]
		}
		if text, ok := value.(string); !ok || strings.TrimSpace(text) == "" {
			c.problem(where, `each of "says" is a string or {"text": ..., "as": ...}`)
			continue
		}
		c.quoted(value, here.String())
	}
}

func (c *checker) picture(value any, where string, pins *[]pin, depth int) {
	if stack, ok := value.([]any); ok {
		if len(stack) == 0 {
			c.problem(where, "an empty list of pictures")
		}
		for index, picture := range stack {
			c.picture(picture, fmt.Sprintf("%s[%d]", where, index), pins, depth)
		}
		return
	}
	picture, _ := value.(map[string]any)
	kind, _ := picture["type"].(string)
	if !pictureTypes[kind] {
		c.problem(where, "unknown picture type %q. Use one of: %s", kind, names(pictureTypes))
		return
	}
	where += " " + kind
	if depth > 2 {
		c.problem(where, "pictures are nested too deep")
		return
	}
	if note, ok := picture["pin"]; ok {
		*pins = append(*pins, pin{note, where})
	}
	switch kind {
	case "wording":
		rows := c.list(picture, "rows", where)
		if len(rows) < 1 || len(rows) > 10 {
			c.problem(where, "give 1 to 10 rows")
		}
		for index, row := range rows {
			c.wordingRow(row, fmt.Sprintf("%s row %d", where, index+1), pins)
		}
	case "screenshot":
		if image := c.text(picture, "image", where); image != "" && !c.images[image] {
			c.problem(where, "%q %s", image, notAScreenshot)
		}
	case "beforeAfter":
		for _, side := range []string{"before", "after"} {
			half, ok := picture[side].(map[string]any)
			if !ok {
				c.problem(where, "missing %q", side)
				continue
			}
			c.picture(half["picture"], where+" "+side, pins, depth+1)
		}
	case "code":
		c.named(c.text(picture, "file", where))
		lines := c.list(picture, "lines", where)
		if len(lines) > 16 {
			c.problem(where, "%d lines of code: show 16 at most", len(lines))
		}
		for _, value := range lines {
			line, _ := value.(string)
			if line == "" || !strings.ContainsAny(line[:1], " +-") {
				c.problem(where, `each code line is a string that starts with " ", "+" or "-"`)
				break
			}
			if rest := strings.TrimSpace(line[1:]); rest != "" && rest != "…" && rest != "..." {
				c.quoted(line[1:], c.all)
			}
		}
		if look, ok := picture["look"]; ok {
			marks, isList := look.([]any)
			if !isList || len(marks) < 1 || len(marks) > 4 {
				c.problem(where, `"look" lists 1 to 4 of the lines, counting from 1`)
			}
			for _, mark := range marks {
				if at, ok := mark.(float64); !ok || at != float64(int(at)) || at < 1 || int(at) > len(lines) {
					c.problem(where, `"look" has %v, and there are %d lines`, mark, len(lines))
				}
			}
		}
	case "block":
		if strings.Count(c.text(picture, "text", where), "\n") >= 16 {
			c.problem(where, "a block shows 16 lines at most")
		}
	case "table":
		columns, rows := c.list(picture, "columns", where), c.list(picture, "rows", where)
		if len(columns) < 2 || len(columns) > 5 {
			c.problem(where, "a table has 2 to 5 columns")
		}
		if len(rows) > 14 {
			c.problem(where, "%d rows: show 14 at most", len(rows))
		}
		for _, value := range rows {
			row, ok := value.([]any)
			if !ok || len(row) != len(columns) {
				c.problem(where, "every row needs one cell per column")
				break
			}
			for _, cell := range row {
				c.ticks(cell)
			}
		}
	case "flow":
		ids, arrows := map[string]bool{}, []string{}
		rows := c.list(picture, "rows", where)
		if len(rows) < 1 || len(rows) > 4 {
			c.problem(where, "a flow has 1 to 4 rows")
		}
		for _, value := range rows {
			row, ok := value.([]any)
			if !ok || len(row) < 1 || len(row) > 4 {
				c.problem(where, "each flow row is a list of 1 to 4 nodes")
				continue
			}
			for _, value := range row {
				node, _ := value.(map[string]any)
				id, hasID := node["id"].(string)
				title, hasTitle := node["title"].(string)
				if !hasID || !hasTitle {
					c.problem(where, `a node is {"id": ..., "title": ...}`)
					continue
				}
				ids[id] = true
				to, _ := node["to"].([]any)
				for _, target := range to {
					name, _ := target.(string)
					arrows = append(arrows, name)
				}
				if state, _ := node["state"].(string); !nodeStates[state] {
					c.problem(where, "unknown node state %q", state)
				}
				c.ticks(title)
				c.ticks(node["text"])
			}
		}
		for _, target := range arrows {
			if !ids[target] {
				c.problem(where, "an arrow points at %q, which is not a node id", target)
			}
		}
	case "timeline":
		points := c.list(picture, "points", where)
		if len(points) < 2 || len(points) > 12 {
			c.problem(where, "a timeline has 2 to 12 points")
		}
		for _, value := range points {
			point, _ := value.(map[string]any)
			if at, ok := point["at"].(float64); !ok || at < 0 || at > 100 {
				c.problem(where, `a point is {"at": 0..100, "below": ..., "above": ...}`)
				break
			}
		}
	case "facts":
		items := c.list(picture, "items", where)
		if len(items) < 2 || len(items) > 6 {
			c.problem(where, "give 2 to 6 facts")
		}
		for _, value := range items {
			fact, _ := value.(map[string]any)
			_, hasLabel := fact["label"].(string)
			_, hasValue := fact["value"].(string)
			if !hasLabel || !hasValue {
				c.problem(where, `a fact is {"label": ..., "value": ...}, both strings`)
				break
			}
		}
	case "claims":
		for _, value := range c.list(picture, "rows", where) {
			row, ok := value.(map[string]any)
			if !ok {
				c.problem(where, "a claim row is an object")
				continue
			}
			c.quoted(c.text(row, "says", where), c.description)
			c.ticks(c.text(row, "does", where))
			c.named(row["file"])
		}
	case "renames":
		for _, value := range c.list(picture, "pairs", where) {
			pair, ok := value.([]any)
			if !ok || len(pair) != 2 {
				c.problem(where, "a rename is [old, new]")
				break
			}
			c.quoted(pair[0], c.old)
			c.quoted(pair[1], c.fresh)
		}
	case "steps":
		steps := c.list(picture, "steps", where)
		if len(steps) < 2 || len(steps) > 7 {
			c.problem(where, "give 2 to 7 steps")
		}
		for _, value := range steps {
			step, _ := value.(map[string]any)
			if _, ok := step["title"].(string); !ok {
				c.problem(where, `a step is {"title": ..., "text": ..., "where": ...}`)
				continue
			}
			c.named(step["where"])
		}
	}
}

// shows says whether a picture, or one it is made of, is of this kind.
func shows(value any, kind string) bool {
	switch picture := value.(type) {
	case []any:
		for _, part := range picture {
			if shows(part, kind) {
				return true
			}
		}
	case map[string]any:
		if picture["type"] == kind {
			return true
		}
		for _, side := range []string{"before", "after"} {
			if half, ok := picture[side].(map[string]any); ok && shows(half["picture"], kind) {
				return true
			}
		}
	}
	return false
}

func (c *checker) limit(where, key, text string, limit int) {
	if length := utf8.RuneCountInString(text); length > limit {
		c.problem(where, "%q is %d characters; the limit is %d", key, length, limit)
	}
}

// checkWalkthrough returns every reason the walkthrough cannot be drawn as
// written, and for each scene what was counted of its quoted strings.
func checkWalkthrough(in walkthroughInput, pull *Pull) ([]string, []sceneCheck) {
	c := newChecker(pull)
	for _, field := range [][2]string{{"kind", in.Kind}, {"headline", in.Headline}, {"lede", in.Lede}} {
		if strings.TrimSpace(field[1]) == "" {
			c.problem("walkthrough", "%q is required", field[0])
		}
	}
	c.limit("walkthrough", "headline", in.Headline, 90)
	c.limit("walkthrough", "lede", in.Lede, 220)
	if len(in.Scenes) < 4 || len(in.Scenes) > 10 {
		c.problem("walkthrough", "%d scenes: write 4 to 10", len(in.Scenes))
	}
	for index, scene := range in.Scenes {
		where := fmt.Sprintf("scene %d", index+1)
		c.scenes = append(c.scenes, sceneCheck{Missing: []string{}})
		c.scene = &c.scenes[index]
		if !sceneGroups[scene.Group] {
			c.problem(where, `"group" is one of: %s`, names(sceneGroups))
		}
		for _, field := range []struct {
			key, text string
			limit     int
		}{{"title", scene.Title, 90}, {"short", scene.Short, 44}, {"say", scene.Say, 180}} {
			if strings.TrimSpace(field.text) == "" {
				c.problem(where, "missing %q", field.key)
			}
			c.limit(where, field.key, field.text, field.limit)
			c.ticks(field.text)
		}
		if scene.InDescription == nil {
			c.problem(where, `"inDescription" is true or false`)
		}
		if len(scene.Files) == 0 {
			c.problem(where, `"files" lists at least one path this scene was drawn from`)
		}
		for _, name := range scene.Files {
			if name == "" || len(citedPaths(c.paths, []string{name})) == 0 {
				c.problem(where, `"files" entry %q matches no path in the diff`, name)
			}
		}
		if len(scene.Notes) > 2 {
			c.problem(where, "give 2 notes at most")
		}
		for _, note := range scene.Notes {
			if !strings.HasPrefix(note, "**") {
				c.problem(where, "each note is a string that starts with a **bold lead.**")
			}
			c.limit(where, "note", note, 150)
			c.ticks(note)
		}
		c.limit(where, "ask", scene.Ask, 150)
		var pins []pin
		if scene.Picture == nil {
			c.problem(where, `missing "picture"`)
		} else {
			c.picture(scene.Picture, where, &pins, 0)
			// What is worth reading closely is there to be read: the
			// lines themselves, or the description set against them.
			if scene.Group == "read" && !shows(scene.Picture, "code") && !shows(scene.Picture, "claims") {
				c.problem(where, `a "read" scene includes a code picture with the lines to read`)
			}
		}
		for _, pin := range pins {
			if note, ok := pin.note.(float64); !ok || note != float64(int(note)) || note < 1 || int(note) > len(scene.Notes) {
				c.problem(pin.where, "pin %v has no note to point at (this scene has %d notes)", pin.note, len(scene.Notes))
			}
		}
	}
	// The page shows the first few questions and folds the rest away, so
	// each has to have its place.
	if asked := in.decisions(); len(asked) > 1 || len(in.Decide) > 0 {
		ranked := len(in.Decide) == len(asked)
		for at := range min(len(in.Decide), len(asked)) {
			ranked = ranked && in.Decide[at] == asked[at]+1
		}
		if !ranked {
			numbers := []string{}
			for index, scene := range in.Scenes {
				if scene.Ask != "" {
					numbers = append(numbers, fmt.Sprint(index+1))
				}
			}
			c.problem("walkthrough", `"decide" ranks every scene with an "ask" once, the question that matters most first. They are: %s`, strings.Join(numbers, ", "))
		}
	}
	return c.problems, c.scenes
}

// notAScreenshot ends the problem with a screenshot that is not there. The
// description can be edited after a walkthrough was made, so one that is
// shared is still shown, and the page says the screenshot is gone.
const notAScreenshot = "is not the id of a screenshot in the description"

// citedPaths are the paths a scene's files name: each entry is a path or a
// part of one, usually its end.
func citedPaths(paths, entries []string) []string {
	var cited []string
	for _, name := range paths {
		for _, entry := range entries {
			if entry != "" && strings.Contains(name, entry) {
				cited = append(cited, name)
				break
			}
		}
	}
	return cited
}

// saveWalkthrough checks the walkthrough against the pull request and saves
// it unless the page could not draw it. Strings it quotes that are not in
// the diff do not stop it: the agent is told which, to fix them and save
// again, and the page shows any that remain.
func saveWalkthrough(store *Store, pull *Pull, in walkthroughInput) (walkthroughSaved, error) {
	problems, checks := checkWalkthrough(in, pull)
	if len(problems) > 0 {
		store.noteProgress(func(p *walkProgress) { p.Refused++ })
		return walkthroughSaved{}, fmt.Errorf("walkthrough not saved: the page cannot draw it until these are fixed:\n- %s", strings.Join(problems, "\n- "))
	}
	saved := walkthroughSaved{Saved: true, Missing: []string{}}
	for index, check := range checks {
		saved.Quoted += check.Quoted
		saved.Found += check.Found
		saved.MadeUp += check.MadeUp
		for _, text := range check.Missing {
			saved.Missing = append(saved.Missing, fmt.Sprintf("scene %d: %q", index+1, text))
		}
	}
	saved.Next = "Every quoted string is in the diff. You are done."
	if len(saved.Missing) > 0 {
		saved.Next = "The strings in notFound are shown as quoted but are not in the diff, or not in the file their row names. For each one: correct it to match the code exactly, name the file it is in, or wrap the part that is not literal source text in {braces}, then save the whole walkthrough again. If one still cannot be found after you have read the code again, leave it: the page flags it to the reader."
	}
	stored := storedWalkthrough{
		WrittenAt: time.Now().UTC().Format(time.RFC3339Nano), Viewer: pull.Viewer, Number: pull.Number, HeadSHA: pull.HeadSHA,
		Saves: store.progress().Saves + 1, Tour: in, Checks: checks,
	}
	stored.mark(pull)
	// One that could not be shared as a comment is turned away now, while
	// the agent can still shorten it.
	if packed, err := packWalkthrough(stored); err != nil {
		return walkthroughSaved{}, err
	} else if len(packed) > packedRoom {
		store.noteProgress(func(p *walkProgress) { p.Refused++ })
		return walkthroughSaved{}, fmt.Errorf("walkthrough not saved: it is too long to share (%d characters packed, at most %d). Shorten the longest pictures: fewer lines in code and block pictures, fewer rows in tables", len(packed), packedRoom)
	}
	raw, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return walkthroughSaved{}, err
	}
	if err := store.write("walkthrough.json", raw); err != nil {
		return walkthroughSaved{}, err
	}
	store.noteProgress(func(p *walkProgress) { p.Saves++ })
	return saved, nil
}
