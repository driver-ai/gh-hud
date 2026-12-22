package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

// version is the release's tag, set when one is built (see
// .github/workflows/release.yml). A build from source says dev.
var version = "dev"

// The licenses travel inside the binary, which is all that installing gh hud
// downloads.
//
//go:embed LICENSE
var license string

//go:embed THIRD_PARTY_NOTICES.md
var notices string

const usage = `gh hud: what needs you in a repository, and what everyone else is doing.

  gh hud              open the dashboard: this folder's repository, or what
                      needs you in all repositories
  gh hud sync         collect a fresh snapshot and exit
  gh hud digest       print the summary an agent reads, as JSON
  gh hud mcp          run the MCP server an agent uses to write the briefing,
                      or with --pull the walkthrough of one pull request
  gh hud linear       say whether Linear is connected; with login or logout,
                      store or remove the API key that adds issues
  gh hud version      print which version this is, as --version does
  gh hud licenses     print the license, and those of the software inside

Flags (before or after the command):
  --repo owner/name   show this repository, from any folder (the page's menu
                      switches to others)
  --all               with digest or mcp: all repositories, the page at the
                      top, rather than one
  --port N            dashboard port (default: first free from 7857)
  --every 5m          how often the dashboard collects again; 0 turns it off
  --no-open           do not open the browser
  --version           print which version this is and exit
  --read-only         never change anything on GitHub (Done stays local)
  --pull N            with mcp: the pull request to make a walkthrough of
  --briefing-model M  the Claude model that Update briefing runs, such as
                      sonnet (default: the one claude uses)
  --auto-briefing     update the briefing without a click, when enough has
                      changed since it was written and the page is in view;
                      at most every 30 minutes and 12 times a day, over
                      all repositories together
  --walkthrough-model M
                      the Claude model that Make walkthrough runs
                      (default: the one claude uses)
  --dev               for working on gh hud: serve the pages in web/ from
                      the source beside the binary and reload when they change
`

func main() {
	if err := runCommand(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "gh hud:", err)
		os.Exit(1)
	}
}

func runCommand(args []string) error {
	command := ""
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		command, args = args[0], args[1:]
	}

	flags := flag.NewFlagSet("gh hud", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	repoFlag := flags.String("repo", "", "")
	flags.StringVar(repoFlag, "R", "", "")
	port := flags.Int("port", 0, "")
	every := flags.Duration("every", 5*time.Minute, "")
	noOpen := flags.Bool("no-open", false, "")
	readOnly := flags.Bool("read-only", false, "")
	dev := flags.Bool("dev", false, "")
	model := flags.String("briefing-model", "", "")
	walkModel := flags.String("walkthrough-model", "", "")
	auto := flags.Bool("auto-briefing", false, "")
	pull := flags.Int("pull", 0, "")
	all := flags.Bool("all", false, "")
	showVersion := flags.Bool("version", false, "")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}

	if *auto && command != "" {
		return fmt.Errorf("--auto-briefing goes with the dashboard, not with %s", command)
	}
	if *showVersion {
		command = "version"
	}
	if *all && *repoFlag != "" {
		return fmt.Errorf("--all is every repository, so it does not go with --repo")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch command {
	case "version":
		fmt.Println(version)
		return nil
	case "licenses":
		fmt.Printf("%s\n%s", license, notices)
		return nil
	case "help":
		fmt.Print(usage)
		return nil
	case "mcp":
		switch {
		case *pull != 0 && (*all || *pull < 0):
			return fmt.Errorf("--pull is the number of one pull request in one repository")
		case *pull != 0:
			return runPullMCP(ctx, *repoFlag, *pull)
		case *all:
			return runAllMCP(ctx)
		}
		return runMCP(ctx, *repoFlag)
	case "linear":
		return runLinear(ctx, flags.Args(), *repoFlag)
	case "", "sync", "digest":
	default:
		return fmt.Errorf("unknown command %q\n\n%s", command, usage)
	}
	switch {
	case *all && command == "digest":
		return printAllDigest(ctx)
	case *all:
		return fmt.Errorf("--all goes with digest or mcp")
	}

	if *pull != 0 {
		return fmt.Errorf("--pull goes with mcp")
	}
	options := serveOptions{port: *port, open: !*noOpen, readOnly: *readOnly, every: *every, dev: *dev, model: *model, walkModel: *walkModel, auto: *auto}
	// The dashboard shows a repository only when asked for one, by --repo or
	// by being run in its clone. Elsewhere it starts on the view of all
	// repositories, which is collected once at the start and after that
	// only for a tab that shows it or a menu that counts from it.
	repo, err := resolveRepo(ctx, *repoFlag, command != "")
	if errors.Is(err, errNoRepo) && command == "" {
		return serve(ctx, Repo{}, nil, options)
	}
	if err != nil {
		return err
	}
	store, err := openStore(repo)
	if err != nil {
		return err
	}
	if err := remember(repo); err != nil {
		return err
	}

	switch command {
	case "sync":
		started := time.Now()
		snapshot, err := syncNow(ctx, repo, store, untilMade(ctx), func(step string) { fmt.Fprintln(os.Stderr, " ", step) })
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "%s: %d open, %d merged in %d days, %d notifications, in %s\n", repo.Slug(),
			len(snapshot.OpenPRs), len(snapshot.MergedPRs), mergedWindowDays, len(snapshot.Notifications),
			time.Since(started).Round(time.Second))
		return nil
	case "digest":
		snapshot, _ := store.viewersSnapshot(ctx)
		if snapshot == nil {
			if snapshot, err = syncNow(ctx, repo, store, untilMade(ctx), func(string) {}); err != nil {
				return err
			}
		}
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(buildDigest(snapshot, store.read("state.json", "{}")))
	}
	return serve(ctx, repo, store, options)
}
