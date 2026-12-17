package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"
)

// walk is the state of one pull request's walkthrough in this process:
// whether the agent is making it now, since when, and how the last run
// ended if it failed.
type walk struct {
	making  bool
	started time.Time
	err     string
}

type walkStatus struct {
	// CanMake says the dashboard can run the agent itself.
	CanMake bool   `json:"canMake"`
	Making  bool   `json:"making"`
	Started string `json:"started,omitempty"`
	Error   string `json:"error"`
	// Read, Saves and Refused are how far the agent has come (see walkProgress).
	Read      bool   `json:"read"`
	Saves     int    `json:"saves"`
	Refused   int    `json:"refused"`
	WrittenAt string `json:"writtenAt"`
	// ReadOnly says nothing may be written to GitHub, so nothing is shared.
	ReadOnly bool   `json:"readOnly"`
	Page     string `json:"page"`
	Dev      bool   `json:"dev"`
}

func (d *dashboard) walkOf(number int) *walk {
	if d.walks == nil {
		d.walks = map[int]*walk{}
	}
	if d.walks[number] == nil {
		d.walks[number] = &walk{}
	}
	return d.walks[number]
}

// makeWalkthrough asks the agent for a walkthrough unless it is already
// making this one. Like a briefing, only a click starts it: it takes several
// minutes of the viewer's Claude usage.
func (d *dashboard) makeWalkthrough(ctx context.Context, number int, store *Store, agent, model string) {
	d.mu.Lock()
	state := d.walkOf(number)
	if state.making {
		d.mu.Unlock()
		return
	}
	state.making, state.started, state.err = true, time.Now(), ""
	d.mu.Unlock()
	// What the last run noted is not this run's.
	_ = store.write("progress.json", []byte("{}"))

	go func() {
		err := runAgent(ctx, agent, agentJob{
			prompt: walkthroughPrompt, server: []string{"mcp", "--repo", d.repo.Slug(), "--pull", itoa(number)}, tools: walkthroughTools,
			model: model, timeout: walkthroughTimeout, what: "a walkthrough", writtenAt: store.walkthroughAt,
		})
		d.mu.Lock()
		state.making = false
		if err != nil {
			state.err = err.Error()
			fmt.Fprintf(os.Stderr, "%s#%d: walkthrough failed: %v\n", d.name(), number, err)
		}
		d.mu.Unlock()
	}()
}

// pullHandler is a handler for one pull request of an open dashboard, with
// the folder its files are kept in.
type pullHandler func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request)

func (s *server) ofPull(handle pullHandler) http.HandlerFunc {
	return s.of(func(d *dashboard, w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil || number <= 0 || d.all {
			sendError(w, http.StatusNotFound, "not a pull request's number")
			return
		}
		store, err := d.store.pullStore(number)
		if err != nil {
			sendError(w, http.StatusInternalServerError, err.Error())
			return
		}
		handle(d, number, store, w, r)
	})
}

// pullRoutes are the addresses of a pull request's page, under the
// repository's: /owner/name/pull/123/ and its data beside it.
func (s *server) pullRoutes(ctx context.Context, mux *http.ServeMux) {
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}", s.pageGuard(func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		slug := slugFrom(r)
		if slug == "" || err != nil || number <= 0 {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/"+slug+"/pull/"+itoa(number)+"/", http.StatusMovedPermanently)
	}))
	// As with a repository's page, asking for this one changes nothing: the
	// page opens the repository itself, by POST, and asks the reader first
	// when another site sent them here.
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/{$}", s.pageGuard(func(w http.ResponseWriter, r *http.Request) { s.servePage(s.pull, w, r) }))
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/api/page", s.guard(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]string{"page": s.pull.version()})
		sendJSON(w, raw)
	}))
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/pull.json", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		pull, err := loadPull(r.Context(), d.repo, store, number)
		if err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		raw, _ := json.Marshal(struct {
			*Pull
			Images []pullImage `json:"images"`
		}{pull, pullImages(pull.Body)})
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/image/{id}", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		pull, err := loadPull(r.Context(), d.repo, store, number)
		if err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		raw, kind, err := loadImage(r.Context(), d.repo, store, pull, r.PathValue("id"))
		if err != nil {
			status := http.StatusBadGateway
			if errors.Is(err, errNoImage) {
				status = http.StatusNotFound
			}
			sendError(w, status, err.Error())
			return
		}
		w.Header().Set("Content-Type", kind)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/walkthrough.json", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		// The newest of the viewer's own and those shared on the pull request.
		raw := []byte("{}")
		if pull, err := loadPull(r.Context(), d.repo, store, number); err == nil {
			if view := walkthroughFor(r.Context(), d.repo, store, pull); view != nil {
				raw, _ = json.Marshal(view)
			}
		}
		sendJSON(w, raw)
	})))
	mux.HandleFunc("POST /{owner}/{name}/pull/{number}/api/share", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		if s.readOnly {
			sendError(w, http.StatusForbidden, "started with --read-only")
			return
		}
		pull, err := loadPull(r.Context(), d.repo, store, number)
		if err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		ref, err := shareWalkthrough(r.Context(), d.repo, store, pull)
		if err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		raw, _ := json.Marshal(ref)
		sendJSON(w, raw)
	})))
	mux.HandleFunc("GET /{owner}/{name}/pull/{number}/api/status", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		view := walkStatus{CanMake: s.agent != "", ReadOnly: s.readOnly, Page: s.pull.version(), Dev: s.pull.file != ""}
		d.mu.Lock()
		state := d.walkOf(number)
		view.Making, view.Error = state.making, state.err
		if state.making {
			view.Started = state.started.UTC().Format(time.RFC3339)
		}
		d.mu.Unlock()
		if view.Making {
			progress := store.progress()
			view.Read, view.Saves, view.Refused = progress.Read != "", progress.Saves, progress.Refused
		}
		var stored struct {
			WrittenAt string `json:"writtenAt"`
		}
		_ = json.Unmarshal(store.viewersWalkthrough(r.Context()), &stored)
		view.WrittenAt = stored.WrittenAt
		raw, _ := json.Marshal(view)
		sendJSON(w, raw)
	})))
	mux.HandleFunc("POST /{owner}/{name}/pull/{number}/api/walkthrough", s.guard(s.ofPull(func(d *dashboard, number int, store *Store, w http.ResponseWriter, r *http.Request) {
		if s.agent == "" {
			sendError(w, http.StatusNotImplemented, "claude is not installed")
			return
		}
		// The agent reads the copy the page shows, so there must be one.
		if _, err := loadPull(r.Context(), d.repo, store, number); err != nil {
			sendError(w, http.StatusBadGateway, err.Error())
			return
		}
		d.makeWalkthrough(ctx, number, store, s.agent, s.walkModel)
		w.WriteHeader(http.StatusAccepted)
	})))
}
