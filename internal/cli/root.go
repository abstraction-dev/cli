// Package cli implements the abstr command surface: an interface to Astrid /
// Agent chat over the backend's /api/cli/ask endpoint.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
)

// version is injected at build time via -ldflags -X (see .goreleaser.yaml).
var version = "dev"

// Main is the CLI entry point. It returns the process exit code.
func Main(args []string) int {
	ctx := context.Background()

	if len(args) > 0 {
		switch args[0] {
		case "login":
			return runLogin(ctx, args[1:])
		case "review":
			return runReview(ctx, args[1:])
		case "workspace", "ws":
			return runWorkspace(ctx, args[1:])
		case "config":
			return runConfig(args[1:])
		case "upgrade", "update":
			return runUpgrade(ctx, args[1:])
		case "help", "-h", "--help":
			printUsage(os.Stdout)
			return exitOK
		case "version", "-v", "--version":
			fmt.Println("abstr " + version)
			return exitOK
		}
	}

	return runAsk(ctx, args)
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `abstr — chat with Astrid from your terminal

Usage:
  abstr [flags] [question]            Ask a question. With no question on a TTY, opens an interactive session.
  echo "question" | abstr             Ask via piped stdin.
  abstr review [pr-url]                Review the current branch (pushed to GitHub), or a pull request,
                                      showing live progress and then the findings.
  abstr review --follow <id>          Reattach to a running review.
  abstr review resolve <issue-id> --as <verdict>
                                      Rule on an issue: fixed, invalid, wont_fix, duplicate or open.
  abstr review confirm [id] [--yes]   Start a review held over the organization's review function cap
                                      (default: the current branch's held review). Asks first unless --yes.
  abstr login                         Store your API key and pick a workspace.
  abstr workspace [list|use <slug>]   Manage the current workspace.
  abstr config [path|show]            Inspect CLI configuration.
  abstr config set auto_upgrade <b>   Toggle automatic upgrades (true|false).
  abstr upgrade [--check]             Update abstr to the latest release.

Flags:
  -w, -workspace <slug>   Workspace to query (a UUID slug).
  -pr <url>               Scope the question to a GitHub pull request URL.
  -api-url <url>          Backend base URL (default https://app.abstraction.dev).
  -config <path>          Config file (default ~/.abstr.json).
  -h                      Show this help.

Review flags:
  -base <branch>          Branch a pre-review compares against (default: the repository's default branch).
  -title <text>           A pre-review's title, which the review reads as a pull request's.
  -description <text>     A pre-review's description, read likewise; re-reviews keep both until given new ones.
  -no-wait                Start the review and return without following it.
  -json                   Emit progress, the outcome and the findings as NDJSON.

Resolve flags:
  -as <verdict>           fixed, invalid, wont_fix, duplicate, or open to reopen.
  -reason <text>          Why; required for invalid and wont_fix.
  -duplicate-of <id>      The issue a duplicate repeats; only for duplicate.
  -report <id>            Review the issue is in (default: the current branch's review that holds it).

A branch without a pull request is pre-reviewed: only you see it and nothing is posted to GitHub.
Ctrl-C while following detaches; the review keeps running.

Interactive commands: /chats, /pr [url|branch], /pr clear, /workspace [slug], /new, /help, /exit
Interactive keys:     ctrl+r resume a conversation, ctrl+c cancel, ctrl+d quit

Conversations are shared with the web app: /chats (or ctrl+r) lists this workspace's
conversations — the ones started here and the ones started in the app — and picking
one continues it.
`)
}
