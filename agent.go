package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The dashboard can ask for a briefing itself by running the viewer's own
// Claude Code once, without a terminal. The agent gets this binary's MCP
// server and nothing else: no other MCP server, none of Claude Code's own
// tools, and permission for the two hud tools only. So it can do exactly
// what an agent asked to "update gh hud" by hand can do through them.

const (
	agentPrompt = "Update gh hud."
	// A briefing takes a minute or two. Well past that, something is stuck.
	agentTimeout = 10 * time.Minute
	agentServer  = "gh-hud"
)

// findAgent returns the path of Claude Code, or "" when it is not installed.
func findAgent() string {
	path, err := exec.LookPath("claude")
	if err != nil {
		return ""
	}
	return path
}

// The tools of this binary's MCP server that each job may call.
var (
	briefingTools    = []string{"hud_digest", "hud_save_briefing"}
	walkthroughTools = []string{"hud_pull_request", "hud_pull_diff", "hud_pull_screenshot", "hud_save_walkthrough"}
)

// walkthroughTimeout is longer than a briefing's: the agent reads a whole
// diff and usually saves more than once.
const walkthroughTimeout = 30 * time.Minute

// agentArgs is the command line after "claude". server is the arguments that
// start this binary's MCP server for what the job is on: `mcp --repo
// owner/name` for a repository's briefing, `mcp --all` for the view of all
// of them, `mcp --repo owner/name --pull 123` for a walkthrough. tools are
// the ones of that server the agent may call. The prompt goes in on standard
// input, because several of these flags take any number of values and would
// swallow a prompt that followed them.
func agentArgs(self string, server []string, model string, tools []string) ([]string, error) {
	config, err := json.Marshal(map[string]any{"mcpServers": map[string]any{
		agentServer: map[string]any{"command": self, "args": server},
	}})
	if err != nil {
		return nil, err
	}
	allowed := make([]string, len(tools))
	for index, tool := range tools {
		allowed[index] = "mcp__" + agentServer + "__" + tool
	}
	args := []string{
		"--print", "--no-session-persistence", "--strict-mcp-config",
		"--mcp-config", string(config),
		"--tools", "",
		"--allowedTools", strings.Join(allowed, ","),
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	return args, nil
}

// agentJob is one unattended run of the agent: what it is asked, the MCP
// server it is given, and how to tell that it saved something.
type agentJob struct {
	prompt  string
	server  []string
	tools   []string
	model   string
	timeout time.Duration
	// what names the thing it saves, for an error: "a briefing".
	what string
	// writtenAt is when that was last saved.
	writtenAt func() string
}

// writeBriefingNow runs the agent for a briefing and waits for it.
func writeBriefingNow(ctx context.Context, agent, model string, server []string, writtenAt func() string) error {
	return runAgent(ctx, agent, agentJob{prompt: agentPrompt, server: server, tools: briefingTools, model: model, timeout: agentTimeout, what: "a briefing", writtenAt: writtenAt})
}

// runAgent runs the agent and waits for it. Exiting cleanly is not enough:
// it has worked only if the writtenAt of what it saves has moved.
func runAgent(ctx context.Context, agent string, job agentJob) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args, err := agentArgs(self, job.server, job.model, job.tools)
	if err != nil {
		return err
	}
	writtenAt, agentTimeout := job.writtenAt, job.timeout
	before := writtenAt()

	ctx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, agent, args...)
	cmd.Stdin = strings.NewReader(job.prompt)
	out, err := cmd.CombinedOutput()
	said := lastLine(out)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("claude was stopped after %s without finishing", agentTimeout)
	case err != nil && said != "":
		return fmt.Errorf("claude: %s", said)
	case err != nil:
		return fmt.Errorf("claude: %w", err)
	case writtenAt() == before:
		if said == "" {
			said = "it said nothing"
		}
		return fmt.Errorf("claude finished without saving %s: %s", job.what, said)
	}
	return nil
}

// lastLine is the end of what the agent printed, which is where it says what
// went wrong, kept short enough for a tooltip.
func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	line := strings.TrimSpace(lines[len(lines)-1])
	if runes := []rune(line); len(runes) > 300 {
		line = string(runes[:300]) + "…"
	}
	return line
}
