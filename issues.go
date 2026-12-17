package main

// Issue is one issue from a tracker, in the one shape the page and the
// digest read whichever tracker it came from. A tracker's collector fills it
// and nothing after that asks where it came from, except to say so.
type Issue struct {
	// Source is the tracker: "linear".
	Source string `json:"source"`
	// Key is what people call the issue and what a pull request names to
	// refer to it, such as ENG-1234.
	Key   string `json:"key"`
	Title string `json:"title"`
	URL   string `json:"url"`
	// State is the tracker's own word for where the issue is, such as "In
	// Review", which a team may have named anything. Stage is which of the
	// stages below that state is, so that nothing has to know a team's names.
	State string `json:"state"`
	Stage string `json:"stage"`
	// Assignee is the GitHub login of whoever the issue is assigned to, when
	// the tracker's user could be matched to one, and AssigneeName what the
	// tracker calls them. Both are empty for an issue assigned to nobody.
	Assignee     string `json:"assignee,omitempty"`
	AssigneeName string `json:"assigneeName,omitempty"`
	// Priority is 1 for urgent down to 4 for low, and 0 when none is set.
	Priority  int    `json:"priority,omitempty"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	// StartedAt is when work on it began and ClosedAt when it was finished or
	// cancelled, where the tracker says.
	StartedAt string `json:"startedAt,omitempty"`
	ClosedAt  string `json:"closedAt,omitempty"`
	// PRs are the pull requests in this repository that the tracker has linked
	// to the issue, by number. A pull request that names the issue's key in
	// its title or branch is found from the pull request's side instead (see
	// PR.Linear), so the two can disagree, and where they do is worth showing.
	PRs []int `json:"prs"`
}

// The stages of an issue, from not yet looked at to closed.
const (
	stageTriage   = "triage"
	stageBacklog  = "backlog"
	stageTodo     = "todo"
	stageStarted  = "started"
	stageDone     = "done"
	stageCanceled = "canceled"
)

// Tracker says where a snapshot's issues came from and how that went. It is
// nil when no tracker is set up, which is how the page knows to show nothing
// about issues rather than that there are none.
type Tracker struct {
	Source string `json:"source"`
	// Teams are the tracker's teams whose issues were asked for.
	Teams []string `json:"teams"`
	// AsOf is when the issues were last read. It is empty until a reading
	// succeeds.
	AsOf string `json:"asOf,omitempty"`
	// Error is why the last reading failed, in words for the page. The issues
	// beside it are then the ones read at AsOf, or none when the tracker
	// refused the key.
	Error string `json:"error,omitempty"`
	// More says the tracker had more issues than were read.
	More bool `json:"more,omitempty"`
}
