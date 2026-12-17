package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
)

// A walkthrough is shared by putting it on its pull request as a comment, so
// a teammate's gh hud shows it without making it again. The comment has two
// halves. The first is for a person reading GitHub: the headline, each scene
// in a sentence, what there is to decide, and which commit it was made from.
// The second is the whole walkthrough, packed, inside an HTML comment that
// GitHub does not draw.
//
// Nothing in it is taken on trust. The reader's own gh hud checks it against
// the diff it fetched itself, and compares what the pull request changed
// when the walkthrough was made with what it changes now.

const (
	// shareMark opens the packed half. The number is the format's, and one
	// this gh hud does not know is left alone.
	shareMark = "<!-- gh-hud:walkthrough:v1"
	shareEnd  = "-->"
	// commentRoom is the longest comment GitHub takes. It counts characters;
	// bytes are counted here, which is never fewer.
	commentRoom = 65536
	// packedRoom is how long the packed half may be, which leaves the rest
	// for the half a person reads. A walkthrough that packs to more is not
	// saved: ten scenes at their limits come to about a quarter of it.
	packedRoom = 48000
	// unpackedRoom bounds what a comment may unpack to.
	unpackedRoom = 4 << 20
	// shareFresh is how long the walkthroughs found on a pull request are
	// shown before GitHub is asked again.
	shareFresh = 2 * time.Minute
)

// sharedPayload is the packed half, as written into the comment.
type sharedPayload struct {
	V      int    `json:"v"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	// HeadSHA is the commit the diff ended at and Base the branch it was
	// taken against: when either differs, the pull request has moved.
	HeadSHA string `json:"headSha"`
	Base    string `json:"base"`
	MadeAt  string `json:"madeAt"`
	By      string `json:"by"`
	// Diff marks everything the pull request changed, and Files what it
	// changed in each file a scene was drawn from (see filePrint).
	Diff   string            `json:"diff"`
	Files  map[string]string `json:"files"`
	Tour   walkthroughInput  `json:"tour"`
	Checks []sceneCheck      `json:"checks"`
}

// filePrint is a short mark of what a diff changes in one file: the lines
// it adds and removes, not where they sit. A branch that is rebased or has
// its base merged in moves every line number and much of the context while
// changing nothing the pull request does, and the mark stays the same.
func filePrint(file pullFile) string {
	hash := sha256.New()
	fmt.Fprintf(hash, "%s\x00%s\x00", file.Status, file.From)
	for _, hunk := range file.Hunks {
		for _, line := range hunk.Lines {
			if line[0] != " " {
				fmt.Fprintf(hash, "%s%s\n", line[0], line[1])
			}
		}
	}
	return hex.EncodeToString(hash.Sum(nil))[:12]
}

// diffPrint is the mark of a whole diff: every path with its own mark.
func diffPrint(files []pullFile) string {
	lines := make([]string, 0, len(files))
	for _, file := range files {
		lines = append(lines, file.Path+"\x00"+filePrint(file))
	}
	sort.Strings(lines)
	hash := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(hash[:])[:16]
}

// scenePrints are the marks of the files the scenes were drawn from.
func scenePrints(pull *Pull, tour walkthroughInput) map[string]string {
	paths := make([]string, 0, len(pull.Files))
	for _, file := range pull.Files {
		paths = append(paths, file.Path)
	}
	cited := map[string]bool{}
	for _, scene := range tour.Scenes {
		for _, path := range citedPaths(paths, scene.Files) {
			cited[path] = true
		}
	}
	prints := map[string]string{}
	for _, file := range pull.Files {
		if cited[file.Path] {
			prints[file.Path] = filePrint(file)
		}
	}
	return prints
}

// mark fills in what a walkthrough needs to be compared with a later state
// of its pull request. pull is the one it was checked against.
func (w *storedWalkthrough) mark(pull *Pull) {
	w.Repo, w.Base = pull.Repo, pull.Base
	w.Diff, w.Files = diffPrint(pull.Files), scenePrints(pull, w.Tour)
}

// sinceMade is how the pull request stands now against the walkthrough.
type sinceMade struct {
	// Moved says the head commit is another one, or the base branch is.
	Moved bool `json:"moved"`
	// Base is the branch the walkthrough was made against, when the pull
	// request has since been pointed at another.
	Base string `json:"base,omitempty"`
	// Commits counts the commits added since, when GitHub can count them,
	// and Rewritten says the commits before were replaced, as a rebase does.
	Commits   int  `json:"commits"`
	Rewritten bool `json:"rewritten"`
	// Known says the walkthrough carries marks to compare by. Then Same says
	// the pull request changes exactly what it did, and otherwise Scenes are
	// the scenes (from 1) drawn from a file whose changes are different now,
	// and Files those files.
	Known  bool     `json:"known"`
	Same   bool     `json:"same"`
	Scenes []int    `json:"scenes"`
	Files  []string `json:"files"`
}

// compareSince says what has changed in pull since the walkthrough was made.
func compareSince(w *storedWalkthrough, pull *Pull) sinceMade {
	since := sinceMade{Scenes: []int{}, Files: []string{}}
	if w.Base != "" && w.Base != pull.Base {
		since.Base = w.Base
	}
	since.Moved = w.HeadSHA != pull.HeadSHA || since.Base != ""
	if !since.Moved || w.Diff == "" {
		return since
	}
	since.Known = true
	since.Same = w.Diff == diffPrint(pull.Files)
	if since.Same {
		return since
	}
	now := map[string]string{}
	paths := make([]string, 0, len(pull.Files))
	for _, file := range pull.Files {
		now[file.Path] = filePrint(file)
		paths = append(paths, file.Path)
	}
	changed := map[string]bool{}
	for path, print := range w.Files {
		if now[path] != print {
			changed[path] = true
			since.Files = append(since.Files, path)
		}
	}
	sort.Strings(since.Files)
	// A scene names its files by a path or the end of one, so the paths it
	// meant are found among those it was marked with and those there now.
	for path := range w.Files {
		if _, ok := now[path]; !ok {
			paths = append(paths, path)
		}
	}
	for index, scene := range w.Tour.Scenes {
		for _, path := range citedPaths(paths, scene.Files) {
			if changed[path] {
				since.Scenes = append(since.Scenes, index+1)
				break
			}
		}
	}
	return since
}

// countSince asks GitHub how many commits lie between the commit the
// walkthrough was made from and the head now. The answer for a pair of
// commits never changes, so it is kept.
func (s *Store) countSince(ctx context.Context, repo Repo, from, to string, since *sinceMade) {
	var kept struct {
		From, To      string
		Ahead, Behind int
	}
	if json.Unmarshal(s.read("since.json", "{}"), &kept) != nil || kept.From != from || kept.To != to {
		kept.From, kept.To = from, to
		err := ghJSON(ctx, &kept, "api", "repos/"+repo.Slug()+"/compare/"+from+"..."+to+"?per_page=1", "--jq", "{Ahead: .ahead_by, Behind: .behind_by}")
		if err != nil {
			// GitHub no longer has the commit it was made from: it was
			// replaced, and nothing was kept that pointed at it.
			since.Rewritten = true
			return
		}
		if raw, err := json.Marshal(kept); err == nil {
			_ = s.write("since.json", raw)
		}
	}
	since.Commits, since.Rewritten = kept.Ahead, kept.Behind > 0
}

// packWalkthrough is the packed half of a comment: the walkthrough as JSON,
// compressed, in base64, which holds nothing that could end the HTML
// comment around it.
func packWalkthrough(w storedWalkthrough) (string, error) {
	raw, err := json.Marshal(sharedPayload{
		V: 1, Repo: w.Repo, Number: w.Number, HeadSHA: w.HeadSHA, Base: w.Base, MadeAt: w.WrittenAt, By: w.Viewer,
		Diff: w.Diff, Files: w.Files, Tour: w.Tour, Checks: w.Checks,
	})
	if err != nil {
		return "", err
	}
	var packed bytes.Buffer
	zip, _ := gzip.NewWriterLevel(&packed, gzip.BestCompression)
	if _, err := zip.Write(raw); err != nil {
		return "", err
	}
	if err := zip.Close(); err != nil {
		return "", err
	}
	text := base64.StdEncoding.EncodeToString(packed.Bytes())
	var out strings.Builder
	out.WriteString(shareMark + "\n")
	for len(text) > 0 {
		cut := min(len(text), 100)
		out.WriteString(text[:cut] + "\n")
		text = text[cut:]
	}
	out.WriteString(shareEnd)
	return out.String(), nil
}

// unpackWalkthrough reads the walkthrough out of a comment's text.
func unpackWalkthrough(body string) (storedWalkthrough, error) {
	_, rest, found := strings.Cut(body, shareMark)
	if !found {
		return storedWalkthrough{}, errors.New("no walkthrough in this comment")
	}
	packed, _, found := strings.Cut(rest, shareEnd)
	if !found {
		return storedWalkthrough{}, errors.New("the walkthrough in this comment is cut short")
	}
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(packed), ""))
	if err != nil {
		return storedWalkthrough{}, fmt.Errorf("the walkthrough in this comment is not readable: %w", err)
	}
	zip, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return storedWalkthrough{}, fmt.Errorf("the walkthrough in this comment is not readable: %w", err)
	}
	text, err := io.ReadAll(io.LimitReader(zip, unpackedRoom+1))
	if err != nil || len(text) > unpackedRoom {
		return storedWalkthrough{}, errors.New("the walkthrough in this comment is not readable")
	}
	var in sharedPayload
	if err := json.Unmarshal(text, &in); err != nil {
		return storedWalkthrough{}, fmt.Errorf("the walkthrough in this comment is not readable: %w", err)
	}
	if in.V != 1 || in.Number == 0 || in.HeadSHA == "" || in.MadeAt == "" || len(in.Tour.Scenes) == 0 {
		return storedWalkthrough{}, errors.New("the walkthrough in this comment is incomplete")
	}
	return storedWalkthrough{
		WrittenAt: in.MadeAt, Viewer: in.By, Repo: in.Repo, Number: in.Number, HeadSHA: in.HeadSHA, Base: in.Base,
		Diff: in.Diff, Files: in.Files, Tour: in.Tour, Checks: in.Checks,
	}, nil
}

// forGitHub makes a line of a walkthrough safe to put in a comment as
// Markdown: it must not name an account, which GitHub would notify, link an
// issue by its number, or open an HTML tag.
func forGitHub(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	// A walkthrough marks text it made up with {braces}, for the page.
	text = strings.NewReplacer("{", "", "}", "").Replace(text)
	return strings.NewReplacer("<", "&lt;", "@", "@​", "#", "#​").Replace(text)
}

// commentFor is the comment that shares a walkthrough. With full false the
// readable half keeps only the scenes' titles, for one that would otherwise
// be too long.
func commentFor(w storedWalkthrough, full bool) (string, error) {
	packed, err := packWalkthrough(w)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "### Walkthrough: %s\n\n", forGitHub(w.Tour.Headline))
	if full {
		fmt.Fprintf(&out, "%s\n\n", forGitHub(w.Tour.Lede))
	}
	for index, scene := range w.Tour.Scenes {
		fmt.Fprintf(&out, "%d. **%s**", index+1, forGitHub(scene.Title))
		if full && scene.Say != "" {
			fmt.Fprintf(&out, " %s", forGitHub(scene.Say))
		}
		if scene.InDescription != nil && !*scene.InDescription {
			out.WriteString(" _Not in the description._")
		}
		out.WriteString("\n")
	}
	for at, index := range w.Tour.decisions() {
		if at == 0 {
			out.WriteString("\n**To decide**\n")
		}
		fmt.Fprintf(&out, "- %s _(scene %d)_\n", forGitHub(w.Tour.Scenes[index].Ask), index+1)
	}
	var quoted, found, madeUp int
	for _, check := range w.Checks {
		quoted, found, madeUp = quoted+check.Quoted, found+check.Found, madeUp+check.MadeUp
	}
	made := w.WrittenAt
	if at, err := time.Parse(time.RFC3339Nano, w.WrittenAt); err == nil {
		made = at.UTC().Format("2 January 2006 at 15:04 UTC")
	}
	// A commit's id written out is a link to it on GitHub.
	fmt.Fprintf(&out, "\n<sub>Made by %s's agent with gh hud on %s, from commit %s into `%s`. %d of %d quoted strings were found in the diff", forGitHub(w.Viewer), made, w.HeadSHA, forGitHub(w.Base), found, quoted)
	if madeUp > 0 {
		fmt.Fprintf(&out, "; %d more are marked as made up", madeUp)
	}
	out.WriteString(". The pictures and the code open in gh hud, which also says what has changed since.</sub>\n\n")
	out.WriteString(packed)
	return out.String(), nil
}

// shareBody is the comment for a walkthrough, cut down to its titles when
// the whole of it is longer than GitHub takes.
func shareBody(w storedWalkthrough) (string, error) {
	for _, full := range []bool{true, false} {
		body, err := commentFor(w, full)
		if err != nil {
			return "", err
		}
		if len(body) <= commentRoom {
			return body, nil
		}
	}
	return "", errors.New("this walkthrough is too long for a GitHub comment")
}

// shareRef is where on GitHub a walkthrough is, and who put it there when.
type shareRef struct {
	ID  int64  `json:"id"`
	URL string `json:"url"`
	By  string `json:"by"`
	At  string `json:"at"`
}

// sharedComment is a comment on the pull request that holds a walkthrough.
type sharedComment struct {
	ID      int64  `json:"id"`
	URL     string `json:"url"`
	User    string `json:"user"`
	Assoc   string `json:"assoc"`
	Updated string `json:"updated"`
	Body    string `json:"body,omitempty"`
}

// found is one walkthrough read from the pull request's comments.
type foundShare struct {
	Ref  shareRef          `json:"ref"`
	Walk storedWalkthrough `json:"walk"`
}

// sharedOn is what was last found on the pull request, and for whom.
type sharedOn struct {
	CheckedAt string       `json:"checkedAt"`
	Viewer    string       `json:"viewer"`
	Found     []foundShare `json:"found"`
}

const commentFields = `{id, url: .html_url, user: .user.login, assoc: .author_association, updated: .updated_at, body}`

// trustedShare says whether a walkthrough in a comment is shown. Anyone may
// comment on a public repository's pull request, so one is taken only from
// the viewer or from someone the repository counts as its own.
func trustedShare(comment sharedComment, viewer string) bool {
	switch comment.Assoc {
	case "OWNER", "MEMBER", "COLLABORATOR":
		return true
	}
	return comment.User == viewer
}

// listShared reads the walkthroughs in the pull request's comments.
func listShared(ctx context.Context, repo Repo, number int, viewer string) ([]foundShare, error) {
	raw, err := run(ctx, "", "gh", "api", "--paginate", "repos/"+repo.Slug()+"/issues/"+itoa(number)+"/comments?per_page=100",
		"--jq", `.[] | select(.body | contains("`+shareMark+`")) | `+commentFields)
	if err != nil {
		return nil, err
	}
	found := []foundShare{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for decoder.More() {
		var comment sharedComment
		if err := decoder.Decode(&comment); err != nil {
			return nil, fmt.Errorf("gh api: unreadable answer: %w", err)
		}
		walk, err := unpackWalkthrough(comment.Body)
		if err != nil || walk.Number != number || !trustedShare(comment, viewer) {
			continue
		}
		found = append(found, foundShare{Ref: shareRef{ID: comment.ID, URL: comment.URL, By: comment.User, At: comment.Updated}, Walk: walk})
	}
	return found, nil
}

// sharedWalkthroughs are the walkthroughs on the pull request, from the
// list kept in store while that is recent and from GitHub otherwise. When
// GitHub cannot be asked, the kept list is shown.
func (s *Store) sharedWalkthroughs(ctx context.Context, repo Repo, number int) []foundShare {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil
	}
	var kept sharedOn
	if json.Unmarshal(s.read("shared.json", "{}"), &kept) != nil || kept.Viewer != viewer.Login {
		kept = sharedOn{}
	}
	if at, err := time.Parse(time.RFC3339, kept.CheckedAt); err == nil && time.Since(at) < shareFresh {
		return kept.Found
	}
	found, err := listShared(ctx, repo, number, viewer.Login)
	if err != nil {
		return kept.Found
	}
	s.keepShared(viewer.Login, found)
	return found
}

func (s *Store) keepShared(viewer string, found []foundShare) {
	raw, err := json.Marshal(sharedOn{CheckedAt: time.Now().UTC().Format(time.RFC3339), Viewer: viewer, Found: found})
	if err == nil {
		_ = s.write("shared.json", raw)
	}
}

// walkthroughView is what the page is given: the walkthrough to show, whose
// it is, where it is shared, and how the pull request stands against it.
type walkthroughView struct {
	storedWalkthrough
	// Mine says the viewer's own agent made it.
	Mine bool `json:"mine"`
	// Shared is the comment that holds this walkthrough, as it is now.
	Shared *shareRef `json:"shared,omitempty"`
	// Older is the comment of the viewer's that holds an earlier one, which
	// sharing would replace.
	Older *shareRef `json:"older,omitempty"`
	Since sinceMade `json:"since"`
}

// drawable checks a walkthrough that came from a comment against the pull
// request as it is read here. Against the commit it was made from, it is
// checked as the agent's own is, and what was counted is counted again.
// Against a later commit a file it names may be gone, which is what the
// page then says, and its own counts stand, for the commit they were made at.
func drawable(walk *storedWalkthrough, pull *Pull) bool {
	problems, checks := checkWalkthrough(walk.Tour, pull)
	same := walk.HeadSHA == pull.HeadSHA
	for _, problem := range problems {
		if strings.HasSuffix(problem, notAScreenshot) {
			continue
		}
		if same || !strings.Contains(problem, "matches no path in the diff") {
			return false
		}
	}
	if same || len(walk.Checks) != len(walk.Tour.Scenes) {
		walk.Checks = checks
	}
	return true
}

// walkthroughFor picks the walkthrough the page shows for a pull request:
// the newest of the viewer's own and those shared on it.
func walkthroughFor(ctx context.Context, repo Repo, store *Store, pull *Pull) *walkthroughView {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil
	}
	var view *walkthroughView
	var own storedWalkthrough
	if json.Unmarshal(store.read("walkthrough.json", "{}"), &own) == nil && own.WrittenAt != "" && own.Viewer == viewer.Login {
		view = &walkthroughView{storedWalkthrough: own, Mine: true}
	}
	for _, shared := range store.sharedWalkthroughs(ctx, repo, pull.Number) {
		ref := shared.Ref
		switch {
		case view != nil && view.Mine && shared.Walk.WrittenAt == own.WrittenAt && shared.Walk.Viewer == own.Viewer:
			view.Shared = &ref
		case view == nil || shared.Walk.WrittenAt > view.WrittenAt:
			walk := shared.Walk
			if !drawable(&walk, pull) {
				continue
			}
			view = &walkthroughView{storedWalkthrough: walk, Mine: walk.Viewer == viewer.Login, Shared: &ref}
		case view.Mine && ref.By == viewer.Login && view.Shared == nil:
			view.Older = &ref
		}
	}
	if view == nil {
		return nil
	}
	view.Since = compareSince(&view.storedWalkthrough, pull)
	if view.Since.Moved && view.HeadSHA != pull.HeadSHA {
		store.countSince(ctx, repo, view.HeadSHA, pull.HeadSHA, &view.Since)
	}
	return view
}

// shareWalkthrough puts the viewer's own walkthrough on the pull request:
// in the comment of theirs that already holds one, or in a new comment.
func shareWalkthrough(ctx context.Context, repo Repo, store *Store, pull *Pull) (*shareRef, error) {
	viewer, err := whoAmI(ctx)
	if err != nil {
		return nil, err
	}
	var own storedWalkthrough
	if json.Unmarshal(store.read("walkthrough.json", "{}"), &own) != nil || own.WrittenAt == "" || own.Viewer != viewer.Login {
		return nil, errors.New("there is no walkthrough of yours to share")
	}
	if own.Diff == "" {
		// Made before walkthroughs were marked. The marks can still be taken
		// while the pull request is at the commit it was made from.
		if own.HeadSHA != pull.HeadSHA {
			return nil, errors.New("the pull request has changed since this walkthrough was made: make it again to share it")
		}
		own.mark(pull)
		if raw, err := json.MarshalIndent(own, "", "  "); err == nil {
			_ = store.write("walkthrough.json", raw)
		}
	}
	body, err := shareBody(own)
	if err != nil {
		return nil, err
	}
	found, err := listShared(ctx, repo, pull.Number, viewer.Login)
	if err != nil {
		return nil, err
	}
	var comment sharedComment
	args := []string{"api", "--method", "POST", "repos/" + repo.Slug() + "/issues/" + itoa(pull.Number) + "/comments"}
	for _, shared := range found {
		if shared.Ref.By == viewer.Login {
			args = []string{"api", "--method", "PATCH", "repos/" + repo.Slug() + "/issues/comments/" + fmt.Sprint(shared.Ref.ID)}
			break
		}
	}
	if err := ghJSON(ctx, &comment, append(args, "-f", "body="+body, "--jq", commentFields+" | del(.body)")...); err != nil {
		return nil, err
	}
	ref := shareRef{ID: comment.ID, URL: comment.URL, By: comment.User, At: comment.Updated}
	kept := []foundShare{{Ref: ref, Walk: own}}
	for _, shared := range found {
		if shared.Ref.ID != ref.ID {
			kept = append(kept, shared)
		}
	}
	store.keepShared(viewer.Login, kept)
	return &ref, nil
}
