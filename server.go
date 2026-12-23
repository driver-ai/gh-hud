package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The dashboard is compiled into the binary. Nothing an agent writes can
// change how it looks: agents only ever supply briefing.json.
//
//go:embed web/index.html
var indexHTML []byte

// pullHTML is the page of one pull request (see pull.go).
//
//go:embed web/pull.html
var pullHTML []byte

// page is where the dashboard's HTML comes from. Normally that is the copy in
// the binary. With --dev it is the source file, read again on every request,
// so an edit shows up without a build.
type page struct {
	// file is the source file in --dev mode and "" otherwise.
	file     string
	embedded string
	built    []byte
}

// newPage is the page called name in the web folder, whose copy in the
// binary is built.
func newPage(dev bool, name string, built []byte) (*page, error) {
	if !dev {
		sum := sha256.Sum256(built)
		return &page{embedded: hex.EncodeToString(sum[:6]), built: built}, nil
	}
	// The source sits beside the binary: gh runs an extension through a
	// symlink to its folder, and that folder is the checkout.
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if err != nil {
		return nil, fmt.Errorf("--dev: cannot find the binary's folder: %w", err)
	}
	file := filepath.Join(filepath.Dir(exe), "web", name)
	if _, err := os.Stat(file); err != nil {
		return nil, fmt.Errorf("--dev needs the source beside the binary: %w", err)
	}
	return &page{file: file, built: built}, nil
}

func (p *page) html() ([]byte, error) {
	if p.file == "" {
		return p.built, nil
	}
	return os.ReadFile(p.file)
}

// version changes whenever the page does. An open dashboard compares it with
// the one it loaded and reloads itself when they differ.
func (p *page) version() string {
	if p.file == "" {
		return p.embedded
	}
	info, err := os.Stat(p.file)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d-%d", info.ModTime().UnixNano(), info.Size())
}

const (
	firstPort    = 7857
	portAttempts = 10
	maxBody      = 1 << 20
)

type server struct {
	readOnly bool
	host     string
	page     *page
	// pull is the page of one pull request.
	pull *page
	// agent is the path of Claude Code, or "" when it is not installed.
	agent string
	model string
	// walkModel is the model a walkthrough is made with, "" for claude's own.
	walkModel string
	// every is how often a dashboard collects again, 0 for never.
	every time.Duration
	// auto is set with --auto-briefing, and given to every dashboard.
	auto *autoBriefing
	// all is the view of all repositories, at the page's own address. It
	// starts collecting with the server, since the repository menu's counts
	// are its own (see repoList).
	all      *dashboard
	allStart sync.Once

	mu sync.Mutex
	// open are the dashboards of this process by lower-cased owner/name, the
	// way GitHub matches names.
	open map[string]*dashboard
	// opening are the dashboards being looked up on GitHub, by the name asked for.
	opening map[string]*opening
}

// dashboard is one repository open in this process: its folder and its own
// collection and briefing, which run beside any other dashboard's. The view
// of all repositories is one too, with no repository or folder of its own.
type dashboard struct {
	repo  Repo
	store *Store
	// all marks the view of all repositories (see all.go).
	all bool

	// collecting is held by whatever is writing the snapshot, a collection or
	// a refresh of the notifications alone, so neither saves over the other.
	collecting sync.Mutex

	mu       sync.Mutex
	syncing  bool
	progress string
	lastErr  string
	briefing bool
	briefErr string
	// briefAuto says the briefing being written, or the one that last
	// failed, was started by the dashboard and not by a click.
	briefAuto bool
	// walks are the walkthroughs asked for in this process, by pull request.
	walks map[int]*walk
	// again asks for one more collection once the one running ends.
	again bool
	// watched is when a page last asked for this dashboard's status.
	watched time.Time
	// failed is when a collection last failed.
	failed time.Time

	// auto is set when the dashboard may start a briefing itself (see
	// autobrief.go), and the rest is what that goes by.
	auto *autoBriefing
	// due is how long collections have found a briefing due.
	due dueFor
	// seen is when a page last said it has the dashboard in view.
	seen time.Time
	// wrote is the writtenAt of the briefing it last found.
	wrote string
	// agedView is what last changed since the briefing, agedFor the files it
	// was worked out from, and agedAt when.
	agedView *driftView
	agedFor  string
	agedAt   time.Time
}

// opening is a dashboard being opened. However many requests ask for it at
// once, GitHub is asked once and they all get its answer.
type opening struct {
	done      chan struct{}
	dashboard *dashboard
	err       error
}

type statusView struct {
	Repo        string `json:"repo"`
	Syncing     bool   `json:"syncing"`
	Progress    string `json:"progress"`
	Error       string `json:"error"`
	GeneratedAt string `json:"generatedAt"`
	// Revision goes up each time a part of the collection under way lands.
	Revision   int    `json:"revision"`
	BriefingAt string `json:"briefingAt"`
	// WalkedAt is when the newest walkthrough listed was made.
	WalkedAt string `json:"walkedAt"`
	// CanBrief says the dashboard can ask the agent for a briefing itself.
	CanBrief      bool   `json:"canBrief"`
	Briefing      bool   `json:"briefing"`
	BriefingError string `json:"briefingError"`
	// BriefingAuto says nobody clicked for the briefing those two are about.
	BriefingAuto bool `json:"briefingAuto"`
	// BriefingDrift is what changed since the briefing was written, nil when
	// nothing did.
	BriefingDrift *driftView `json:"briefingDrift,omitempty"`
	ReadOnly      bool       `json:"readOnly"`
	Page          string     `json:"page"`
	Dev           bool       `json:"dev"`
}

// status is what a page polls. The view of all repositories has no
// repository, and its briefing is the one written for the account signed in.
func (s *server) status(ctx context.Context, d *dashboard) statusView {
	view := statusView{ReadOnly: s.readOnly, CanBrief: s.agent != "", Page: s.page.version(), Dev: s.page.file != ""}
	d.mu.Lock()
	view.Syncing, view.Progress, view.Error = d.syncing, d.progress, d.lastErr
	view.Briefing, view.BriefingError, view.BriefingAuto = d.briefing, d.briefErr, d.briefAuto
	d.mu.Unlock()
	view.GeneratedAt, view.Revision = d.made(ctx)
	if !d.all {
		view.Repo = d.repo.Slug()
		_, view.BriefingAt = d.store.viewersBriefing(ctx)
	} else if briefing, _ := viewersAllBriefing(ctx); briefing != nil {
		view.BriefingAt = briefing.WrittenAt
	}
	if view.BriefingAt != "" {
		view.BriefingDrift = d.aged(ctx, view.BriefingAt)
	}
	if walks := d.viewersWalks(ctx); len(walks) > 0 {
		view.WalkedAt = walks[0].WrittenAt
	}
	return view
}

// made is when the snapshot shown was collected and its revision, or "" when
// there is none yet.
func (d *dashboard) made(ctx context.Context) (string, int) {
	var path string
	if d.all {
		path = (&Store{dir: rootDir()}).path(allFile)
	} else {
		path = d.store.path("data.json")
	}
	head, ok := readHead(path)
	if !ok || !isViewer(ctx, head.Viewer.Login) {
		return "", 0
	}
	return head.GeneratedAt, head.Revision
}

// name is how the terminal names the dashboard.
func (d *dashboard) name() string {
	if d.all {
		return "all repositories"
	}
	return d.repo.Slug()
}

// repoName matches one part of owner/name as GitHub allows it. Anything else
// cannot be a repository, so it is turned away before GitHub or the disk is
// asked about it.
var repoName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// ownerName is stricter: logins are letters, digits and hyphens, and the
// underscore of an enterprise's managed users. With no dot in an owner, no
// folder made for a repository can be mistaken for gh hud's own files at
// the top of the data folder, such as all.json.
var ownerName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// slugFrom is the owner/name in a request's address, or "" when it cannot
// name a repository. An owner cannot start with a hyphen, which would also
// make it a flag to gh.
func slugFrom(r *http.Request) string {
	owner, name := r.PathValue("owner"), r.PathValue("name")
	if !validName(owner, name) {
		return ""
	}
	return owner + "/" + name
}

// validName says owner/name can name a repository.
func validName(owner, name string) bool {
	for _, part := range []string{owner, name} {
		if !repoName.MatchString(part) || part == "." || part == ".." {
			return false
		}
	}
	return ownerName.MatchString(owner) && owner[0] != '-'
}

// find is the open dashboard of owner/name, or nil.
func (s *server) find(slug string) *dashboard {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[strings.ToLower(slug)]
}

// openRepo returns the dashboard of slug, opening it first if this process
// has not. The lookup runs under the process's context: a request given up on
// does not cut it off for the others waiting on it.
func (s *server) openRepo(process, request context.Context, slug string) (*dashboard, error) {
	key := strings.ToLower(slug)
	s.mu.Lock()
	if d := s.open[key]; d != nil {
		s.mu.Unlock()
		return d, nil
	}
	op := s.opening[key]
	if op == nil {
		op = &opening{done: make(chan struct{})}
		s.opening[key] = op
		go func() {
			op.dashboard, op.err = s.add(process, slug)
			s.mu.Lock()
			delete(s.opening, key)
			s.mu.Unlock()
			close(op.done)
		}()
	}
	s.mu.Unlock()
	select {
	case <-op.done:
		return op.dashboard, op.err
	case <-request.Done():
		return nil, request.Err()
	}
}

// add looks the repository up and opens its dashboard. A name GitHub
// redirects, after a rename, can turn out to be a dashboard already open. The
// dashboard also answers to the name it was asked for, so a page at the old
// address keeps working and opening it again does not ask GitHub again.
func (s *server) add(ctx context.Context, slug string) (*dashboard, error) {
	repo, err := lookupRepo(ctx, slug)
	if err != nil {
		return nil, err
	}
	store, err := openStore(repo)
	if err != nil {
		return nil, err
	}
	key := strings.ToLower(repo.Slug())
	s.mu.Lock()
	d := s.open[key]
	added := d == nil
	if added {
		d = &dashboard{repo: repo, store: store, auto: s.auto}
		s.open[key] = d
	}
	if asked := strings.ToLower(slug); s.open[asked] == nil {
		s.open[asked] = d
	}
	s.mu.Unlock()
	if added {
		go d.keepFresh(ctx, s.every, false)
	}
	return d, nil
}

// writeBriefing asks the agent for a new briefing unless it is already
// writing one. It takes a minute or two of the viewer's Claude usage, so a
// click starts it, and with --auto-briefing the dashboard itself, when
// enough has changed and someone is looking (see autobrief.go). It says
// whether this call started one. auto is for one nobody clicked for, which
// the page says, and done, when not nil, is told how it ended.
func (d *dashboard) writeBriefing(ctx context.Context, agent, model string, auto bool, done func(error)) bool {
	d.mu.Lock()
	if d.briefing {
		d.mu.Unlock()
		return false
	}
	d.briefing, d.briefErr, d.briefAuto = true, "", auto
	d.mu.Unlock()

	go func() {
		mcpArgs, writtenAt := []string{"mcp", "--repo", d.repo.Slug()}, d.store.briefingAt
		if d.all {
			mcpArgs, writtenAt = []string{"mcp", "--all"}, allBriefingAt
		}
		err := writeBriefingNow(ctx, agent, model, mcpArgs, writtenAt)
		d.mu.Lock()
		d.briefing = false
		if err != nil {
			d.briefErr = err.Error()
			fmt.Fprintln(os.Stderr, d.name()+": briefing failed:", err)
		}
		d.mu.Unlock()
		if done != nil {
			done(err)
		}
	}()
	return true
}

// historyPatience is how long a collection waits for the first copy of the
// history. Making it can take minutes on a very large repository, and the
// page should not wait that long for its first snapshot.
const historyPatience = 10 * time.Second

// sync starts a collection unless one is already running.
func (d *dashboard) sync(ctx context.Context) {
	d.mu.Lock()
	if d.syncing {
		d.mu.Unlock()
		return
	}
	d.syncing, d.progress, d.lastErr = true, "starting", ""
	d.mu.Unlock()

	// A collection that stops waiting for the first copy of the history goes
	// ahead without ownership, and another shows it once the copy is made.
	wait := historyWait{process: ctx, patience: historyPatience, landed: func() { d.syncAgain(ctx) }}
	progress := func(step string) {
		d.mu.Lock()
		d.progress = step
		d.mu.Unlock()
	}
	go func() {
		var err error
		d.collecting.Lock()
		if d.all {
			_, err = collectAll(ctx, progress)
		} else {
			_, err = syncNow(ctx, d.repo, d.store, wait, progress)
		}
		d.collecting.Unlock()
		d.mu.Lock()
		d.syncing, d.progress = false, ""
		if err != nil {
			d.lastErr, d.failed = err.Error(), time.Now()
			fmt.Fprintln(os.Stderr, d.name()+": sync failed:", err)
		}
		again := d.again
		d.again = false
		d.mu.Unlock()
		if err == nil && ctx.Err() == nil {
			d.collected(ctx)
		}
		if again && ctx.Err() == nil {
			d.sync(ctx)
		}
	}()
}

// syncAgain is for something that lands too late for the collection under
// way: it starts one, or one more after the one running. If another starts
// in between, that one is late enough.
func (d *dashboard) syncAgain(ctx context.Context) {
	d.mu.Lock()
	running := d.syncing
	d.again = d.again || running
	d.mu.Unlock()
	if !running {
		d.sync(ctx)
	}
}

// refreshNotifications reads the viewer's inbox again and nothing else, and
// answers once the snapshot has it. While a collection runs it waits for the
// end of it, since the collection may have read the inbox already.
func (d *dashboard) refreshNotifications(w http.ResponseWriter, r *http.Request) {
	d.collecting.Lock()
	defer d.collecting.Unlock()
	var err error
	if d.all {
		err = refreshAllInbox(r.Context())
	} else {
		err = refreshInbox(r.Context(), d.repo, d.store)
	}
	switch {
	case errors.Is(err, errNoSnapshot):
		sendError(w, http.StatusConflict, err.Error())
	case err != nil:
		sendError(w, http.StatusBadGateway, err.Error())
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// watchWindow is how long a dashboard counts as open in a browser after its
// page last asked for its status. The page asks every 20 seconds, and a
// browser slows a hidden tab's timers to about once a minute.
const watchWindow = 3 * time.Minute

func (d *dashboard) watch() {
	d.mu.Lock()
	d.watched = time.Now()
	d.mu.Unlock()
}

// inView says the page asking for a status is in view, as its browser tells
// it: the tab is the one shown and its window is not minimized.
func inView(r *http.Request) bool { return r.URL.Query().Get("visible") == "1" }

func (d *dashboard) isSyncing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.syncing
}

func (d *dashboard) failedWithin(span time.Duration) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Since(d.failed) < span
}

// collectIfMissing starts a collection when a page asks for a dashboard that
// has no snapshot the account signed in may see, and none is under way. That
// is a dashboard opened before `gh auth switch`: keepFresh judged its snapshot
// when it opened, and would leave the page collecting nothing until its timer,
// or for good with --every 0. After a collection fails it waits countsRetry,
// so a page asking every few seconds does not start one each time.
func (d *dashboard) collectIfMissing(request, process context.Context) {
	if d.isSyncing() || d.failedWithin(countsRetry) {
		return
	}
	if made, _ := d.made(request); made == "" {
		d.sync(process)
	}
}

func (d *dashboard) isWatched() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return time.Since(d.watched) < watchWindow
}

// keepFresh collects when the snapshot is missing or stale, then every
// `every`. With always, which is for the repository gh hud was started for,
// the timer collects whether or not a page is open, as gh hud always has.
// Without, only while a page shows the dashboard: a repository looked at once
// should not cost GitHub requests for as long as gh hud runs.
func (d *dashboard) keepFresh(ctx context.Context, every time.Duration, always bool) {
	made, _ := d.made(ctx)
	stale := made == ""
	if made != "" {
		at, err := time.Parse(time.RFC3339, made)
		// With refreshing turned off, a snapshot of any age is what was asked for.
		stale = err != nil || (every > 0 && time.Since(at) > every)
	}
	if stale {
		d.sync(ctx)
	}
	if every <= 0 {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if always || d.isWatched() {
				d.sync(ctx)
			}
		}
	}
}

// view is the view of all repositories, which keeps itself fresh from when
// gh hud starts as a repository opened in the page does: collected if
// stale, then on the timer while a page shows it.
func (s *server) view(ctx context.Context) *dashboard {
	s.allStart.Do(func() { go s.all.keepFresh(ctx, s.every, false) })
	return s.all
}

// guard keeps other websites away from this local server. A page on another
// origin can make a browser send requests here, so the Host must be ours
// (which defeats DNS rebinding) and anything that changes state must carry a
// header a cross-site form or image cannot set. Reading is limited too: an
// image, a script or a hidden frame on another site, or another app on another
// local port, could start GitHub searches through /api/repos or keep a
// dashboard collecting by asking for its status. Browsers say where a request
// comes from in Sec-Fetch-Site, and one from another site is refused unless
// it is the browser going to a page here (see pageGuard), in its own window
// rather than a frame. A request without the header, from curl or an older
// browser, is let through as before. And no site may show the dashboard in a
// frame, where a click meant for it could land on Done.
func (s *server) guard(next http.HandlerFunc) http.HandlerFunc {
	return s.guarded(false, next)
}

// pageGuard is guard for the addresses of the page itself, which a link on
// another site may lead to.
func (s *server) pageGuard(next http.HandlerFunc) http.HandlerFunc {
	return s.guarded(true, next)
}

func (s *server) guarded(page bool, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		if r.Host != s.host {
			http.Error(w, "unexpected host", http.StatusForbidden)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
			visit := r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
			if !page || !visit {
				http.Error(w, "request from another site", http.StatusForbidden)
				return
			}
		}
		if r.Method != http.MethodGet && r.Header.Get("X-Gh-Hud") != "1" {
			http.Error(w, "missing X-Gh-Hud header", http.StatusForbidden)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

// arrivedElsewhere says another website brought the reader here, through a
// link, a redirect or a script, rather than the reader typing the address,
// using a bookmark or clicking in the dashboard. The page is then marked, and
// asks the reader before it opens a repository that is not open yet: else any
// website could make gh hud look up and copy the history of any repository
// by sending the browser to its address. A browser that does not say where a
// request comes from gets the page unmarked.
func arrivedElsewhere(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site != "" && site != "none" && site != "same-origin"
}

// arrivedMark is the start of the root element of a page marked that way.
// The page reads the attribute; its version stays that of the unmarked page.
var arrivedMark = []byte(`<html data-arrived="elsewhere"`)

func sendJSON(w http.ResponseWriter, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}

// sendError answers with a JSON error the page can show.
func sendError(w http.ResponseWriter, status int, message string) {
	raw, _ := json.Marshal(map[string]string{"error": message})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

// dashboardHandler is a handler for one open dashboard, the one its address
// names. None is opened here: only POST api/open does that.
type dashboardHandler func(d *dashboard, w http.ResponseWriter, r *http.Request)

// of finds the dashboard a request's address names and hands it on.
func (s *server) of(handle dashboardHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var d *dashboard
		if slug := slugFrom(r); slug != "" {
			d = s.find(slug)
		}
		if d == nil {
			sendError(w, http.StatusNotFound, "not open")
			return
		}
		handle(d, w, r)
	}
}

func file(name, fallback string) dashboardHandler {
	return func(d *dashboard, w http.ResponseWriter, r *http.Request) { sendJSON(w, d.store.read(name, fallback)) }
}

// putState merges what the page sends into state.json: each top-level key
// sent replaces the file's, and a key not sent is kept. Marks are set one at a
// time through api/triage, from this page or the view of all repositories,
// while a page that sends its catch-up setting may send back the marks it
// read a moment before. So the marks it sends are merged by id too: one sent
// replaces the file's, and one set in the meantime is kept. A mark is never
// removed this way, only through api/triage.
func putState(d *dashboard, w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var sent map[string]json.RawMessage
	if err != nil || json.Unmarshal(raw, &sent) != nil || sent == nil {
		http.Error(w, "state must be a JSON object", http.StatusBadRequest)
		return
	}
	var marks map[string]json.RawMessage
	if triage, ok := sent["triage"]; ok && json.Unmarshal(triage, &marks) != nil {
		http.Error(w, "triage must be a JSON object of marks", http.StatusBadRequest)
		return
	}
	unlock := lockState(d.store.dir)
	defer unlock()
	state := map[string]json.RawMessage{}
	if json.Unmarshal(d.store.read("state.json", "{}"), &state) != nil || state == nil {
		state = map[string]json.RawMessage{}
	}
	for key, value := range sent {
		if key == "triage" {
			if marks, ok := mergeMarks(state[key], value); ok {
				value = marks
			}
		}
		state[key] = value
	}
	if raw, err = json.Marshal(state); err == nil {
		err = d.store.write("state.json", raw)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// mergeMarks is the saved marks with the sent ones set over them, or false
// when the saved ones are not an object of marks, which the sent ones then
// replace. putState has already refused sent marks that are not one.
func mergeMarks(saved, sent json.RawMessage) (json.RawMessage, bool) {
	marks, more := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	if saved != nil && json.Unmarshal(saved, &marks) != nil || json.Unmarshal(sent, &more) != nil {
		return nil, false
	}
	if marks == nil {
		marks = map[string]json.RawMessage{}
	}
	maps.Copy(marks, more)
	merged, err := json.Marshal(marks)
	return merged, err == nil
}

var threadID = regexp.MustCompile(`^\d{1,20}$`)

// maxThreads bounds one request. Done on a whole group sends every row in it.
const maxThreads = 100

// clearThreads does for notifications what GitHub's inbox does for Done and
// Unsubscribe. Done moves a thread out of the inbox, read or not: it stays
// under GitHub's Done filter and returns when something new happens on it.
// Unsubscribe also tells GitHub to ignore the thread, so only a mention
// brings it back.
func (s *server) clearThreads(_ *dashboard, w http.ResponseWriter, r *http.Request) {
	var body struct {
		IDs         []string `json:"ids"`
		Unsubscribe bool     `json:"unsubscribe"`
	}
	valid := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body) == nil &&
		len(body.IDs) > 0 && len(body.IDs) <= maxThreads
	for _, id := range body.IDs {
		valid = valid && threadID.MatchString(id)
	}
	if !valid {
		http.Error(w, fmt.Sprintf("ids must be 1 to %d notification thread ids", maxThreads), http.StatusBadRequest)
		return
	}
	if s.readOnly {
		http.Error(w, "started with --read-only", http.StatusForbidden)
		return
	}

	var (
		wait   sync.WaitGroup
		mu     sync.Mutex
		failed []string
		detail string
	)
	slots := make(chan struct{}, 6)
	for _, id := range body.IDs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := clearThread(r.Context(), id, body.Unsubscribe); err != nil {
				mu.Lock()
				failed, detail = append(failed, id), err.Error()
				mu.Unlock()
			}
		}()
	}
	wait.Wait()
	if len(failed) > 0 {
		// The page puts back the rows GitHub did not take.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_ = json.NewEncoder(w).Encode(map[string]any{"failed": failed, "error": detail})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func clearThread(ctx context.Context, id string, unsubscribe bool) error {
	thread := "notifications/threads/" + id
	// Done also clears unread, so the thread needs no marking read first.
	var steps [][]string
	if unsubscribe {
		// Deleting the subscription is not enough while the viewer watches the
		// repository: only ignoring the thread stops its notifications.
		steps = append(steps, []string{"api", "--method", "PUT", thread + "/subscription", "-F", "ignored=true"})
	}
	steps = append(steps, []string{"api", "--method", "DELETE", thread})
	for _, args := range steps {
		if _, err := run(ctx, "", "gh", args...); err != nil {
			return err
		}
	}
	return nil
}

// maxComment is the longest comment GitHub takes, in characters.
const maxComment = 65536

// closePull closes a pull request the dashboard shows as open, as Close with
// comment does on GitHub: the comment, when one is sent, is posted first, in
// the viewer's name, and the branch is left alone, so reopening it there puts
// it back as it was. It closes only what the last collection listed as open
// and GitHub said the viewer may close, so the page cannot be made to ask for
// anything it does not offer. The command is given the process's time rather
// than the request's: a page that goes away must not leave the comment
// posted and the pull request open. closed then runs, for the collection
// that takes it out of the saved snapshot.
func (s *server) closePull(process context.Context, closed func(*dashboard)) dashboardHandler {
	return func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		var body struct {
			Number  int    `json:"number"`
			Comment string `json:"comment"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&body) != nil || body.Number <= 0 {
			sendError(w, http.StatusBadRequest, "number must be a pull request's number")
			return
		}
		comment := strings.TrimSpace(body.Comment)
		if utf8.RuneCountInString(comment) > maxComment {
			sendError(w, http.StatusBadRequest, fmt.Sprintf("GitHub takes a comment of at most %d characters", maxComment))
			return
		}
		if s.readOnly {
			sendError(w, http.StatusForbidden, "started with --read-only")
			return
		}
		var listed *PR
		if snapshot := d.store.snapshot(); snapshot != nil {
			for i := range snapshot.OpenPRs {
				if snapshot.OpenPRs[i].Number == body.Number {
					listed = &snapshot.OpenPRs[i]
				}
			}
		}
		if listed == nil {
			sendError(w, http.StatusConflict, "not an open pull request as of the last collection")
			return
		}
		if !listed.CanClose {
			sendError(w, http.StatusForbidden, "GitHub does not let you close this pull request")
			return
		}
		args := []string{"pr", "close", itoa(body.Number), "--repo", d.repo.Slug()}
		if comment != "" {
			args = append(args, "--comment", comment)
		}
		if _, err := run(process, "", "gh", args...); err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		closed(d)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (s *server) servePage(page *page, w http.ResponseWriter, r *http.Request) {
	html, err := page.html()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if arrivedElsewhere(r) {
		html = bytes.Replace(html, []byte("<html"), arrivedMark, 1)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(html)
}

// The page asks for everything by a relative address, so the one page serves
// every dashboard from the repository's own address: /owner/name/api/status
// and so on. The process's own routes, under /api/, outrank a repository's
// for an owner called "api" only where both have two parts: /api/status
// answers for the process rather than sending that owner's repository called
// "status" on to /api/status/, which itself works.
func (s *server) routes(ctx context.Context) http.Handler {
	mux := http.NewServeMux()
	// The page at the top is the view of all repositories. Its data is at
	// the process's own addresses below, as a repository's is under its name.
	dashboardPage := func(w http.ResponseWriter, r *http.Request) { s.servePage(s.page, w, r) }
	mux.HandleFunc("GET /{$}", s.pageGuard(dashboardPage))
	mux.HandleFunc("GET /{owner}/{name}", s.pageGuard(func(w http.ResponseWriter, r *http.Request) {
		slug := slugFrom(r)
		if slug == "" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/"+slug+"/", http.StatusMovedPermanently)
	}))
	// The page is the same whatever the names, and asking for it changes
	// nothing. Only the page's POST to api/open opens a repository: another
	// website can make a browser GET any address but cannot send that header,
	// cannot frame the page, and can only send the browser here, which marks
	// the page so it asks the reader first (see guard and arrivedElsewhere).
	mux.HandleFunc("GET /{owner}/{name}/{$}", s.pageGuard(dashboardPage))

	// The status reads the whole snapshot, which is too much for a page that
	// asks every second in --dev mode whether it has changed.
	pageVersion := s.guard(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]string{"page": s.page.version()})
		sendJSON(w, raw)
	})
	mux.HandleFunc("GET /api/page", pageVersion)
	mux.HandleFunc("GET /{owner}/{name}/api/page", pageVersion)
	mux.HandleFunc("GET /api/status", s.guard(func(w http.ResponseWriter, r *http.Request) {
		view := s.view(ctx)
		view.watch()
		if inView(r) {
			view.see(ctx)
		}
		view.collectIfMissing(r.Context(), ctx)
		raw, _ := json.Marshal(s.status(r.Context(), view))
		sendJSON(w, raw)
	}))
	mux.HandleFunc("GET /data.json", s.guard(func(w http.ResponseWriter, r *http.Request) {
		s.view(ctx)
		_, raw := viewersAll(r.Context())
		if raw == nil {
			http.Error(w, "no snapshot yet", http.StatusNotFound)
			return
		}
		sendJSON(w, raw)
	}))
	mux.HandleFunc("POST /api/sync", s.guard(func(w http.ResponseWriter, r *http.Request) {
		s.view(ctx).sync(ctx)
		w.WriteHeader(http.StatusAccepted)
	}))
	mux.HandleFunc("POST /api/sync/notifications", s.guard(func(w http.ResponseWriter, r *http.Request) {
		s.view(ctx).refreshNotifications(w, r)
	}))
	mux.HandleFunc("GET /state.json", s.guard(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]any{"triage": s.allTriage()})
		sendJSON(w, raw)
	}))
	mux.HandleFunc("POST /api/triage", s.guard(setMark))
	mux.HandleFunc("GET /briefing.json", s.guard(func(w http.ResponseWriter, r *http.Request) {
		_, raw := viewersAllBriefing(r.Context())
		if raw == nil {
			raw = []byte("{}")
		}
		sendJSON(w, raw)
	}))
	mux.HandleFunc("GET /walkthroughs.json", s.guard(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(s.view(ctx).viewersWalks(r.Context()))
		sendJSON(w, raw)
	}))
	mux.HandleFunc("POST /api/briefing", s.guard(func(w http.ResponseWriter, r *http.Request) {
		if s.agent == "" {
			http.Error(w, "claude is not installed", http.StatusNotImplemented)
			return
		}
		s.view(ctx).writeBriefing(ctx, s.agent, s.model, false, s.auto.clicked())
		w.WriteHeader(http.StatusAccepted)
	}))
	// Thread ids are GitHub's own, not a repository's, so Done works the same here.
	mux.HandleFunc("POST /api/done", s.guard(func(w http.ResponseWriter, r *http.Request) { s.clearThreads(nil, w, r) }))
	mux.HandleFunc("GET /api/repos", s.guard(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(s.repoList(ctx, r.Context()))
		sendJSON(w, raw)
	}))

	mux.HandleFunc("POST /{owner}/{name}/api/open", s.guard(func(w http.ResponseWriter, r *http.Request) {
		slug := slugFrom(r)
		if slug == "" {
			sendError(w, http.StatusNotFound, "not a repository name")
			return
		}
		d, err := s.openRepo(ctx, r.Context(), slug)
		switch {
		case errors.Is(err, errNoSuchRepo):
			sendError(w, http.StatusNotFound, fmt.Sprintf("There is no repository %s on GitHub, or you cannot see it.", slug))
			return
		case err != nil:
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		d.collectIfMissing(r.Context(), ctx)
		// The MCP server follows the dashboard the viewer opened last.
		if err := remember(d.repo); err != nil {
			fmt.Fprintln(os.Stderr, "gh hud: cannot note the repository shown last:", err)
		}
		raw, _ := json.Marshal(map[string]string{"repo": d.repo.Slug()})
		sendJSON(w, raw)
	}))
	mux.HandleFunc("GET /{owner}/{name}/api/status", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		d.watch()
		if inView(r) {
			d.see(ctx)
		}
		d.collectIfMissing(r.Context(), ctx)
		raw, _ := json.Marshal(s.status(r.Context(), d))
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/data.json", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		_, raw := d.store.viewersSnapshot(r.Context())
		if raw == nil {
			http.Error(w, "no snapshot yet", http.StatusNotFound)
			return
		}
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/briefing.json", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		raw, _ := d.store.viewersBriefing(r.Context())
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/walkthroughs.json", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(d.viewersWalks(r.Context()))
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/context.json", s.guard(s.of(file("context.json", "{}"))))
	mux.HandleFunc("GET /{owner}/{name}/state.json", s.guard(s.of(file("state.json", "{}"))))
	mux.HandleFunc("PUT /{owner}/{name}/state.json", s.guard(s.of(putState)))
	mux.HandleFunc("POST /{owner}/{name}/api/sync", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		d.sync(ctx)
		w.WriteHeader(http.StatusAccepted)
	})))
	mux.HandleFunc("POST /{owner}/{name}/api/sync/notifications", s.guard(s.of((*dashboard).refreshNotifications)))
	mux.HandleFunc("POST /{owner}/{name}/api/briefing", s.guard(s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		if s.agent == "" {
			http.Error(w, "claude is not installed", http.StatusNotImplemented)
			return
		}
		d.writeBriefing(ctx, s.agent, s.model, false, s.auto.clicked())
		w.WriteHeader(http.StatusAccepted)
	})))
	mux.HandleFunc("POST /{owner}/{name}/api/done", s.guard(s.of(s.clearThreads)))
	mux.HandleFunc("POST /{owner}/{name}/api/close", s.guard(s.of(s.closePull(ctx, func(d *dashboard) { d.syncAgain(ctx) }))))
	s.pullRoutes(ctx, mux)
	return mux
}

func listen(port int) (net.Listener, error) {
	if port != 0 {
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	}
	var lastErr error
	for candidate := firstPort; candidate < firstPort+portAttempts; candidate++ {
		listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", candidate))
		if err == nil {
			return listener, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

type serveOptions struct {
	port     int
	open     bool
	readOnly bool
	every    time.Duration
	dev      bool
	model    string
	// walkModel is the model a walkthrough is made with.
	walkModel string
	// auto lets the dashboard start briefings itself.
	auto bool
}

// serve runs the dashboard. With no repository (store nil) it starts on the
// view of all repositories.
func serve(ctx context.Context, repo Repo, store *Store, options serveOptions) error {
	page, err := newPage(options.dev, "index.html", indexHTML)
	if err != nil {
		return err
	}
	pullPage, err := newPage(options.dev, "pull.html", pullHTML)
	if err != nil {
		return err
	}
	listener, err := listen(options.port)
	if err != nil {
		return err
	}
	s := &server{readOnly: options.readOnly, host: listener.Addr().String(), page: page, pull: pullPage, agent: findAgent(), model: options.model, walkModel: options.walkModel,
		every: options.every, all: &dashboard{all: true},
		open: map[string]*dashboard{}, opening: map[string]*opening{}}
	if options.auto {
		if s.agent == "" {
			listener.Close()
			return fmt.Errorf("--auto-briefing runs Claude Code, and claude is not installed")
		}
		s.auto = &autoBriefing{agent: s.agent, model: options.model, settle: max(options.every, 0) / 2}
		s.all.auto = s.auto
	}
	url := "http://" + s.host + "/"
	if store != nil {
		// The repository gh hud was started for collects on its timer
		// whether or not a page shows it, as gh hud always has.
		home := &dashboard{repo: repo, store: store, auto: s.auto}
		s.open[strings.ToLower(repo.Slug())] = home
		go home.keepFresh(ctx, options.every, true)
		url += repo.Slug() + "/"
		fmt.Fprintf(os.Stderr, "gh hud: %s at %s (Ctrl+C to stop)\n", repo.Slug(), url)
	} else {
		fmt.Fprintf(os.Stderr, "gh hud: all repositories at %s (Ctrl+C to stop)\n", url)
	}
	if options.dev {
		fmt.Fprintf(os.Stderr, "  --dev: serving %s, open dashboards reload when it changes\n", page.file)
	}

	// The repository menu's counts are the view's, so the view collects now
	// and the menu's first answer is ready before anyone opens it.
	s.view(ctx)
	if options.open {
		openBrowser(url)
	}
	httpServer := &http.Server{Handler: s.routes(ctx), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = httpServer.Close()
	}()
	if err := httpServer.Serve(listener); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func openBrowser(url string) {
	opener := []string{"xdg-open"}
	switch runtime.GOOS {
	case "darwin":
		opener = []string{"open"}
	case "windows":
		opener = []string{"rundll32", "url.dll,FileProtocolHandler"}
	}
	_ = exec.Command(opener[0], append(opener[1:], url)...).Start()
}
