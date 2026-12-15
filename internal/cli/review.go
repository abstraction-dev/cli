package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/abstraction-dev/cli/internal/apiclient"
	"github.com/abstraction-dev/cli/internal/render"

	"github.com/charmbracelet/x/ansi"
)

// runReview reviews the working directory's current branch, or the pull
// request named by URL, and follows the review until it finishes.
func runReview(ctx context.Context, args []string) int {
	if len(args) > 0 {
		switch args[0] {
		case "resolve":
			return runResolve(ctx, args[1:])
		case "confirm":
			return runConfirm(ctx, args[1:])
		}
	}
	fs := flag.NewFlagSet("abstr review", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { printUsage(os.Stderr) }

	var opts runOptions
	var follow string
	var noWait, asJSON bool
	fs.StringVar(&opts.workspace, "w", "", "workspace slug")
	fs.StringVar(&opts.workspace, "workspace", "", "workspace slug")
	fs.StringVar(&opts.configPath, "config", "", "config file path")
	fs.StringVar(&opts.apiURL, "api-url", "", "API base URL")
	var preReview apiclient.StartReviewRequest
	fs.StringVar(&preReview.BaseBranch, "base", "", "branch a pre-review compares against")
	fs.StringVar(&preReview.Title, "title", "", "pre-review title, read as a pull request's")
	fs.StringVar(&preReview.Description, "description", "", "pre-review description, read as a pull request's")
	fs.StringVar(&follow, "follow", "", "review id to follow")
	fs.BoolVar(&noWait, "no-wait", false, "start the review and return")
	fs.BoolVar(&asJSON, "json", false, "emit NDJSON")

	targets, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if len(targets) > 1 || (follow != "" && len(targets) > 0) {
		fmt.Fprintln(os.Stderr, "abstr: review takes one pull request URL, or none to review the current branch")
		return exitUsage
	}

	env, err := ensureConfigured(ctx, opts, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "abstr: "+err.Error())
		return exitCodeFor(err)
	}

	reportID := follow
	if reportID == "" {
		start, err := reviewTarget(targets, preReview, env.render)
		if err != nil {
			env.render.Errorf("abstr: %s", err.Error())
			return exitUsage
		}
		started, err := env.client.StartReview(ctx, env.workspace, start)
		if err != nil {
			return reportRunError(ctx, env, err)
		}
		if asJSON {
			data, _ := json.Marshal(started)
			writeNDJSON(os.Stdout, "started", data)
		}
		if started.ReportID == "" {
			env.render.Info("The review starts once the new head is indexed; run abstr review again in a few minutes.")
			return exitOK
		}
		reportID = started.ReportID
		if noWait {
			env.render.Info("Started review " + reportID + ". Follow it with: abstr review --follow " + reportID)
			return exitOK
		}
	}

	followCtx, stop := signal.NotifyContext(ctx, os.Interrupt)
	defer stop()
	return followReview(followCtx, env, reportID, asJSON)
}

// parseInterspersed parses flags placed before, between or after the
// positional arguments, which it returns; everything after "--" is
// positional.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if parsed := len(args) - fs.NArg(); parsed > 0 && args[parsed-1] == "--" {
			return append(positional, fs.Args()...), nil
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// reviewTarget is the PR URL given, or else the checkout's current branch
// pre-reviewed with preReview's base and intent, warning when it has commits
// GitHub hasn't seen.
func reviewTarget(targets []string, preReview apiclient.StartReviewRequest, r *render.Renderer) (apiclient.StartReviewRequest, error) {
	if len(targets) == 1 {
		if !isGitHubPRURL(targets[0]) {
			return apiclient.StartReviewRequest{}, fmt.Errorf("%q is not a pull request URL (e.g. https://github.com/owner/repo/pull/123)", targets[0])
		}
		if preReview.Title != "" || preReview.Description != "" {
			return apiclient.StartReviewRequest{}, errors.New("-title and -description are for a branch pre-review; a pull request is reviewed on its own")
		}
		return apiclient.StartReviewRequest{PRURL: targets[0]}, nil
	}

	repository, branch, err := currentBranch()
	if err != nil {
		return apiclient.StartReviewRequest{}, err
	}
	if ahead, err := git("rev-list", "--count", "origin/"+branch+"..HEAD"); err != nil {
		r.Warn("branch " + branch + " isn't on origin; the review reads GitHub, so push it first")
	} else if n, _ := strconv.Atoi(ahead); n > 0 {
		r.Warn(fmt.Sprintf("%d local commit(s) aren't pushed; the review reads GitHub and won't see them", n))
	}
	preReview.Repository, preReview.Branch = repository, branch
	return preReview, nil
}

// currentBranch is the checkout's GitHub repository (owner/name) and the
// branch checked out in it.
func currentBranch() (repository, branch string, err error) {
	branch, err = git("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", "", fmt.Errorf("not in a git checkout: %w", err)
	}
	if branch == "HEAD" {
		return "", "", errors.New("HEAD is detached; check out the branch to review")
	}
	origin, err := git("remote", "get-url", "origin")
	if err != nil {
		return "", "", errors.New("the checkout has no origin remote")
	}
	repository, ok := githubRepository(origin)
	if !ok {
		return "", "", fmt.Errorf("origin %s is not a GitHub repository", origin)
	}
	return repository, branch, nil
}

// branchReviews are the workspace's reviews of the branch in this
// repository: its pull request's, and the caller's pre-reviews of it.
func branchReviews(ctx context.Context, client *apiclient.Client, workspace, repository, branch string) ([]apiclient.PRReview, error) {
	prs, err := client.PRReviews(ctx, workspace, branch)
	if err != nil {
		return nil, err
	}
	pres, err := client.BranchReviews(ctx, workspace)
	if err != nil {
		return nil, err
	}
	var reviews []apiclient.PRReview
	for _, review := range append(prs, pres...) {
		if review.PRHeadRef == branch && strings.EqualFold(review.RepositoryName, repository) {
			reviews = append(reviews, review)
		}
	}
	return reviews, nil
}

func git(args ...string) (string, error) {
	out, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(out)), err
}

var githubRemoteRe = regexp.MustCompile(`(?i)^(?:[a-z+]+://(?:[^@/]+@)?github\.com/|(?:[^@/:]+@)?github\.com:)([^/]+)/([^/]+?)(?:\.git)?/?$`)

// githubRepository reads owner/name from a GitHub remote URL, in its HTTPS
// or SSH form; a bare path is a local remote, not GitHub.
func githubRepository(remote string) (string, bool) {
	m := githubRemoteRe.FindStringSubmatch(strings.TrimSpace(remote))
	if m == nil {
		return "", false
	}
	return m[1] + "/" + m[2], true
}

// followReview shows the review's progress until it finishes, then its
// verdict and open findings. An interrupt detaches and leaves it running.
func followReview(ctx context.Context, env *appEnv, reportID string, asJSON bool) int {
	view := newProgressView(os.Stderr, render.IsTerminal(os.Stderr), render.TermWidth(os.Stderr))
	onProgress := view.update
	if asJSON {
		onProgress = func(progress apiclient.ReviewProgress) { writeNDJSON(os.Stdout, "progress", progress.Raw) }
	}

	finished, hold, err := followToEnd(ctx, env, reportID, onProgress)
	if ctx.Err() != nil {
		env.render.Info("Detached; the review keeps running. Reattach with: abstr review --follow " + reportID)
		return exitInterrupt
	}
	if err != nil {
		return reportRunError(ctx, env, err)
	}
	if finished.Status == apiclient.PRStatusAwaitingConfirmation {
		return showHold(os.Stdout, reportID, finished, hold, asJSON)
	}

	issues, err := env.client.ReviewIssues(ctx, env.workspace, reportID)
	if err != nil {
		env.render.Warn("could not load the findings: " + err.Error())
	}
	var open []apiclient.ReviewIssue
	for _, issue := range issues {
		if issue.Open() {
			open = append(open, issue)
		}
	}

	if asJSON {
		writeNDJSON(os.Stdout, "finished", finished.Raw)
		findings, _ := json.Marshal(open)
		writeNDJSON(os.Stdout, "findings", findings)
	} else {
		printFindings(os.Stdout, finished, open)
	}
	if finished.Status != "COMPLETED" {
		return exitRuntime
	}
	return exitOK
}

// followToEnd follows the review until it finishes, and on again when it
// ended held but has been confirmed since; hold is why one still waits.
func followToEnd(ctx context.Context, env *appEnv, reportID string, onProgress func(apiclient.ReviewProgress)) (apiclient.ReviewFinished, *apiclient.ReviewHold, error) {
	for follows := 1; ; follows++ {
		finished, err := env.client.FollowReview(ctx, env.workspace, reportID, onProgress)
		if err != nil || finished.Status != apiclient.PRStatusAwaitingConfirmation {
			return finished, nil, err
		}
		page, err := env.client.Review(ctx, env.workspace, reportID)
		if err != nil {
			env.render.Warn("could not load why the review is held: " + err.Error())
			return finished, nil, nil
		}
		if page.Review.Held() {
			return finished, page.Review.Hold, nil
		}
		if follows == maxHeldFollows {
			env.render.Warn("the review was confirmed but its progress still reads held; follow it with abstr review --follow " + reportID)
			return finished, nil, nil
		}
	}
}

// maxHeldFollows bounds how often followToEnd follows a review its progress
// calls held while the review itself says it was confirmed.
const maxHeldFollows = 3

// heldReview is a review held over the review function cap as abstr review
// shows it, and as its held event carries it.
type heldReview struct {
	ReportID string `json:"reportId"`
	*apiclient.ReviewHold
	URL     string `json:"url"`
	Confirm string `json:"confirm"`
}

// showHold says the review waits for confirmation, why, where it is and
// the command that confirms it, in place of the findings it has none of.
func showHold(w io.Writer, reportID string, finished apiclient.ReviewFinished, hold *apiclient.ReviewHold, asJSON bool) int {
	held := heldReview{ReportID: reportID, ReviewHold: hold, URL: finished.URL, Confirm: "abstr review confirm " + reportID}
	if asJSON {
		writeNDJSON(w, "finished", finished.Raw)
		data, _ := json.Marshal(held)
		writeNDJSON(w, "held", data)
	} else {
		printHold(w, held)
	}
	return exitRuntime
}

func printHold(w io.Writer, held heldReview) {
	line := "Review waiting for confirmation"
	if held.ReviewHold != nil {
		line += " · " + holdReason(*held.ReviewHold)
	}
	fmt.Fprintln(w, line)
	if held.URL != "" {
		fmt.Fprintln(w, plain(held.URL))
	}
	fmt.Fprintln(w, "Confirm it with: "+held.Confirm)
}

func holdReason(hold apiclient.ReviewHold) string {
	return fmt.Sprintf("%d changed functions, over the cap of %d", hold.Functions, hold.Cap)
}

func writeNDJSON(w io.Writer, event string, data json.RawMessage) {
	line, _ := json.Marshal(struct {
		Event string          `json:"event"`
		Data  json.RawMessage `json:"data"`
	}{event, data})
	fmt.Fprintf(w, "%s\n", line)
}

// printFindings prints how the review ended and the findings it raises.
func printFindings(w io.Writer, finished apiclient.ReviewFinished, open []apiclient.ReviewIssue) {
	summary := "Review " + plain(prStatusLabel(finished.Status))
	if finished.Verdict != "" {
		summary += " · " + plain(finished.Verdict)
	}
	fmt.Fprintf(w, "%s · %d open finding(s)\n", summary, len(open))
	if finished.URL != "" {
		fmt.Fprintln(w, plain(finished.URL))
	}
	for _, issue := range open {
		location := issue.FilePath
		if issue.StartLine > 0 {
			location += ":" + strconv.Itoa(issue.StartLine)
		}
		title := issue.Title
		if title == "" {
			title = issue.Description
		}
		fmt.Fprintf(w, "\n  #%s [%s] %s\n    %s\n", plain(issue.IssueID), plain(cmp.Or(issue.Severity, issue.Category)), plain(location), indent(title))
		if issue.Title != "" && issue.Description != "" {
			fmt.Fprintf(w, "    %s\n", indent(issue.Description))
		}
	}
}

// progressView draws a review's progress: on a terminal its step list,
// redrawn in place and cut to the terminal's width so no line wraps;
// elsewhere one line per change.
type progressView struct {
	w     io.Writer
	tty   bool
	width int
	drawn int
	last  string
}

func newProgressView(w io.Writer, tty bool, width int) *progressView {
	return &progressView{w: w, tty: tty, width: width}
}

func (v *progressView) update(progress apiclient.ReviewProgress) {
	if !v.tty {
		line := fmt.Sprintf("%3d%% %s", int(progress.Fraction*100), plain(progress.Headline))
		if line != v.last {
			fmt.Fprintln(v.w, line)
			v.last = line
		}
		return
	}

	lines := []string{fmt.Sprintf("%s  %d%%", plain(progress.Headline), int(progress.Fraction*100))}
	for _, step := range progress.Steps {
		lines = append(lines, "  "+stepLine(step))
		for _, substep := range step.Substeps {
			lines = append(lines, "      "+stepLine(substep))
		}
	}
	if v.width > 0 {
		for i, line := range lines {
			lines[i] = ansi.Truncate(line, v.width-1, "…")
		}
	}
	if v.drawn > 0 {
		fmt.Fprintf(v.w, "\x1b[%dF\x1b[J", v.drawn)
	}
	fmt.Fprintln(v.w, strings.Join(lines, "\n"))
	v.drawn = len(lines)
}

var stepIcons = map[string]string{
	"completed": "✓",
	"running":   "●",
	"failed":    "✗",
	"skipped":   "–",
}

// stepLine is a step's state, name, and its count of work, or else its
// detail. A count of one job says nothing and is left out.
func stepLine(step apiclient.ReviewStep) string {
	line := cmp.Or(stepIcons[step.State], "·") + " " + plain(step.Name)
	if step.Done != nil && step.Total != nil && *step.Total > 1 {
		return line + fmt.Sprintf(" (%d/%d)", *step.Done, *step.Total)
	}
	if step.Detail != "" {
		line += " · " + plain(step.Detail)
	}
	return line
}

// plain is server text made safe for one terminal line: escape sequences and
// control characters dropped, newlines folded to spaces.
func plain(s string) string {
	return strings.Join(strings.Fields(strings.Join(strings.Split(sanitize(s), "\n"), " ")), " ")
}

// indent is server text made safe for the terminal, its lines indented under
// a finding.
func indent(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(sanitize(s)), "\n", "\n    ")
}

// sanitize drops escape sequences and every control character but newlines.
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, ansi.Strip(s))
}
