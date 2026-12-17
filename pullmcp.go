package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP server of one pull request is what an agent makes its walkthrough
// through: one tool to read the pull request, one for any of its diff that
// did not fit, one to look at a screenshot, and one to save the walkthrough. The dashboard runs the
// viewer's own Claude Code against it with nothing else to call (see
// agent.go); `gh hud mcp --repo owner/name --pull 123` runs it by hand.

const pullInstructions = `gh hud shows one pull request as a walkthrough: a short series of scenes, each one sentence and one picture, drawn by a page from data you save.

To make it: call hud_pull_request, read the description and the diff it returns, and follow its howTo, which says what a walkthrough is and how to write one. Then call hud_save_walkthrough. Do not call GitHub yourself for this, and do not produce HTML or a page.`

// walkthroughPrompt is all the dashboard tells the agent. What a walkthrough
// is comes from hud_pull_request, so an agent pointed at the server by hand
// is told the same.
const walkthroughPrompt = "Make the walkthrough of the pull request gh hud has open. Call hud_pull_request first: its howTo says what a walkthrough is and how to save one. Follow it."

// diffRoom is how much diff one answer holds, which leaves the rest of
// Claude Code's limit on a tool result for the description and instructions.
const diffRoom = 400000

type pullFileLine struct {
	Path      string `json:"path"`
	Status    string `json:"status"`
	Kind      string `json:"kind"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

type pullRequestOut struct {
	HowTo       string `json:"howTo"`
	Example     string `json:"example"`
	Number      int    `json:"number"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Description string `json:"description"`
	// Screenshots are the images in the description, to look at with
	// hud_pull_screenshot.
	Screenshots []pullImage    `json:"screenshots"`
	Files       []pullFileLine `json:"files"`
	Diff        string         `json:"diff"`
	NotIncluded []string       `json:"notIncluded"`
}

type pullDiffInput struct {
	Paths []string `json:"paths" jsonschema:"paths from files or notIncluded, as written there"`
}

type pullScreenshotInput struct {
	ID string `json:"id" jsonschema:"the id of one of the screenshots hud_pull_request listed"`
}

// screenshotRoom is the largest image handed to the agent: Claude takes 5 MB
// as it is sent, which is a third more than the file.
const screenshotRoom = 3600000

type pullDiffOut struct {
	Diff        string   `json:"diff"`
	NotIncluded []string `json:"notIncluded"`
}

// fitDiff writes the diff of the files wanted, in order, for as long as
// there is room, and returns the paths left out. A file too long for an
// answer of its own is cut, and says so.
func fitDiff(files []pullFile, room int) (string, []string) {
	var out strings.Builder
	left := []string{}
	for _, file := range files {
		var one strings.Builder
		writeFileDiff(&one, file)
		switch {
		case out.Len()+one.Len() <= room:
			out.WriteString(one.String())
		case out.Len() == 0:
			out.WriteString(strings.ToValidUTF8(one.String()[:room], ""))
			out.WriteString("\n(cut here: the rest of this file's diff is too long to send)\n")
		default:
			left = append(left, file.Path)
		}
	}
	return out.String(), left
}

// readingOrder puts what a walkthrough is drawn from first: source,
// migrations, config and docs as the diff has them, then fixtures and tests.
// Generated files, such as a lock file, are left to be asked for by name.
func readingOrder(files []pullFile) []pullFile {
	var first, later []pullFile
	for _, file := range files {
		switch file.Kind {
		case "generated":
		case "test", "fixture":
			later = append(later, file)
		default:
			first = append(first, file)
		}
	}
	return append(first, later...)
}

func runPullMCP(process context.Context, repoFlag string, number int) error {
	open := func(ctx context.Context) (*Pull, *Store, error) {
		repo, err := resolveRepo(ctx, repoFlag, true)
		if err != nil {
			return nil, nil, err
		}
		store, err := openStore(repo)
		if err != nil {
			return nil, nil, err
		}
		store, err = store.pullStore(number)
		if err != nil {
			return nil, nil, err
		}
		pull, err := loadPull(ctx, repo, store, number)
		return pull, store, err
	}

	server := mcp.NewServer(&mcp.Implementation{Name: "gh-hud", Version: version}, &mcp.ServerOptions{Instructions: pullInstructions})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_pull_request",
		Meta:        mcp.Meta{"anthropic/maxResultSizeChars": maxDigestChars},
		Description: "Read the pull request a walkthrough is to be made of: its description, its changed files and its diff, with howTo, the instructions for making the walkthrough. Call this first.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, pullRequestOut, error) {
		pull, store, err := open(ctx)
		if err != nil {
			return nil, pullRequestOut{}, err
		}
		out := pullRequestOut{HowTo: walkthroughBrief, Example: walkthroughExample, Number: pull.Number, Title: pull.Title, Author: pull.Author, Description: pull.Body, Screenshots: pullImages(pull.Body), Files: []pullFileLine{}}
		for _, file := range pull.Files {
			out.Files = append(out.Files, pullFileLine{file.Path, file.Status, file.Kind, file.Additions, file.Deletions})
		}
		out.Diff, out.NotIncluded = fitDiff(readingOrder(pull.Files), diffRoom)
		store.noteProgress(func(p *walkProgress) { p.Read = time.Now().UTC().Format(time.RFC3339) })
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_pull_diff",
		Meta:        mcp.Meta{"anthropic/maxResultSizeChars": maxDigestChars},
		Description: "Read the diff of files that hud_pull_request listed in notIncluded, or of a generated file it leaves out. Any that still do not fit come back in notIncluded: ask for those next.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pullDiffInput) (*mcp.CallToolResult, pullDiffOut, error) {
		pull, _, err := open(ctx)
		if err != nil {
			return nil, pullDiffOut{}, err
		}
		asked := map[string]bool{}
		for _, name := range in.Paths {
			asked[name] = true
		}
		var files []pullFile
		for _, file := range pull.Files {
			if asked[file.Path] {
				files = append(files, file)
				delete(asked, file.Path)
			}
		}
		if len(asked) > 0 {
			unknown := make([]string, 0, len(asked))
			for name := range asked {
				unknown = append(unknown, name)
			}
			return nil, pullDiffOut{}, fmt.Errorf("not paths in this pull request: %s", strings.Join(unknown, ", "))
		}
		var out pullDiffOut
		out.Diff, out.NotIncluded = fitDiff(files, diffRoom)
		return nil, out, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_pull_screenshot",
		Description: "Look at one of the screenshots the author put in the description, by its id.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in pullScreenshotInput) (*mcp.CallToolResult, any, error) {
		repo, err := resolveRepo(ctx, repoFlag, true)
		if err != nil {
			return nil, nil, err
		}
		pull, store, err := open(ctx)
		if err != nil {
			return nil, nil, err
		}
		raw, kind, err := loadImage(ctx, repo, store, pull, in.ID)
		if err != nil {
			return nil, nil, err
		}
		if len(raw) > screenshotRoom {
			return nil, nil, errors.New("too large to show you. The page can still show it: place it by its name and the text around it in the description")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.ImageContent{Data: raw, MIMEType: kind}}}, nil, nil
	})

	mcp.AddTool(server, &mcp.Tool{
		Name:        "hud_save_walkthrough",
		Description: "Save the walkthrough the pull request's page draws. It replaces the previous one. One the page could not draw is refused with the list of what to fix. One that is saved comes back with the quoted strings that are not in the diff: fix those and save again.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in walkthroughInput) (*mcp.CallToolResult, walkthroughSaved, error) {
		pull, store, err := open(ctx)
		if err != nil {
			return nil, walkthroughSaved{}, err
		}
		saved, err := saveWalkthrough(store, pull, in)
		return nil, saved, err
	})

	return server.Run(process, &mcp.StdioTransport{})
}
