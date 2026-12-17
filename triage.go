package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Triage marks stay in each repository's own state.json, whichever page sets
// them: Done or Snooze on a pull request in the view of all repositories also
// clears it on that repository's page, and the reverse. Both mark the same id
// with the same stamp, the item's updatedAt, so one file serves both.

// triageID is the ids the view marks: pull requests by number and
// notification threads by id.
var triageID = regexp.MustCompile(`^(pr:\d{1,10}|notif:\d{1,20})$`)

// maxMark bounds one mark. The page's are a few short fields.
const maxMark = 2 << 10

// stateLocks are one lock for each repository's folder. The view changes
// state.json one mark at a time, reading it and writing it back, and a
// repository's page replaces it whole: the lock keeps the one from writing
// over the other half way.
var stateLocks sync.Map

func lockState(dir string) func() {
	lock, _ := stateLocks.LoadOrStore(dir, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()
	return lock.(*sync.Mutex).Unlock
}

// setMark sets or removes one mark in a repository's state.json and keeps the
// rest of the file. The repository need not be open, or ever have been: its
// folder is made if it is missing, and with no snapshot in it the repository
// is not listed as opened.
func setMark(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Repo string          `json:"repo"`
		ID   string          `json:"id"`
		Mark json.RawMessage `json:"mark"`
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2*maxMark))
	if err != nil || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "the body must be {repo, id, mark}", http.StatusBadRequest)
		return
	}
	owner, name, _ := strings.Cut(body.Repo, "/")
	if !validName(owner, name) {
		http.Error(w, "repo must be owner/name", http.StatusBadRequest)
		return
	}
	if !triageID.MatchString(body.ID) {
		http.Error(w, "id must be pr:<number> or notif:<thread id>", http.StatusBadRequest)
		return
	}
	var object map[string]json.RawMessage
	remove := string(body.Mark) == "null"
	if !remove && (len(body.Mark) > maxMark || json.Unmarshal(body.Mark, &object) != nil || object == nil) {
		http.Error(w, "mark must be a small JSON object, or null to remove it", http.StatusBadRequest)
		return
	}

	store := storeOf(Repo{Owner: owner, Name: name})
	unlock := lockState(store.dir)
	defer unlock()
	// Removing a mark from a repository that has none makes nothing.
	if _, err := os.Stat(store.path("state.json")); remove && os.IsNotExist(err) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err := os.MkdirAll(store.dir, 0o700); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	state := map[string]json.RawMessage{}
	triage := map[string]json.RawMessage{}
	if json.Unmarshal(store.read("state.json", "{}"), &state) != nil || state == nil {
		state = map[string]json.RawMessage{}
	}
	if saved, ok := state["triage"]; ok && json.Unmarshal(saved, &triage) != nil {
		http.Error(w, "state.json has triage that is not an object", http.StatusConflict)
		return
	}
	if triage == nil {
		triage = map[string]json.RawMessage{}
	}
	if remove {
		delete(triage, body.ID)
	} else {
		triage[body.ID] = body.Mark
	}
	if state["triage"], err = json.Marshal(triage); err == nil {
		raw, err = json.Marshal(state)
	}
	if err == nil {
		err = store.write("state.json", raw)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// allTriage is the marks the view uses from every repository's state.json,
// by repository as GitHub spells it where gh hud knows, and by its folder's
// lower-case name where it does not. A repository without such marks is left out.
func (s *server) allTriage() map[string]map[string]json.RawMessage {
	spelled := s.spellings()
	all := map[string]map[string]json.RawMessage{}
	for key, marks := range folderMarks() {
		repo := spelled[key]
		if repo == "" {
			repo = snapshotRepo(filepath.Join(rootDir(), key, "data.json"))
		}
		if repo == "" {
			repo = key
		}
		all[repo] = marks
	}
	return all
}

// folderMarks is the marks the view uses from every repository's state.json,
// by the repository's folder, which is its name in lower case.
func folderMarks() map[string]map[string]json.RawMessage {
	all := map[string]map[string]json.RawMessage{}
	owners, _ := os.ReadDir(rootDir())
	for _, owner := range owners {
		if !owner.IsDir() {
			continue
		}
		names, _ := os.ReadDir(filepath.Join(rootDir(), owner.Name()))
		for _, name := range names {
			raw, err := os.ReadFile(filepath.Join(rootDir(), owner.Name(), name.Name(), "state.json"))
			if !name.IsDir() || err != nil {
				continue
			}
			var state struct {
				Triage map[string]json.RawMessage `json:"triage"`
			}
			_ = json.Unmarshal(raw, &state)
			marks := map[string]json.RawMessage{}
			for id, mark := range state.Triage {
				if triageID.MatchString(id) {
					marks[id] = mark
				}
			}
			if len(marks) > 0 {
				all[owner.Name()+"/"+name.Name()] = marks
			}
		}
	}
	return all
}

// spellings is GitHub's spelling of the repositories gh hud knows without
// reading a repository's snapshot: those in the view and those open, by
// lower-case name.
func (s *server) spellings() map[string]string {
	spelled := map[string]string{}
	if view := loadAll(); view != nil {
		for _, pr := range view.PRs {
			spelled[strings.ToLower(pr.Repo)] = pr.Repo
		}
		for _, n := range view.Notifications {
			spelled[strings.ToLower(n.Repo)] = n.Repo
		}
	}
	s.mu.Lock()
	for _, d := range s.open {
		spelled[strings.ToLower(d.repo.Slug())] = d.repo.Slug()
	}
	s.mu.Unlock()
	return spelled
}

// snapshotRepo is the repository a snapshot is of, or "". The name is among
// the first fields, so this reads only as far as it.
func snapshotRepo(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return ""
	}
	for range 5 {
		key, err := decoder.Token()
		if err != nil {
			return ""
		}
		if key == "repo" {
			var repo string
			_ = decoder.Decode(&repo)
			return repo
		}
		var skipped json.RawMessage
		if decoder.Decode(&skipped) != nil {
			return ""
		}
	}
	return ""
}
