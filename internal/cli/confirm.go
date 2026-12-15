package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/abstraction-dev/cli/internal/apiclient"
	"github.com/abstraction-dev/cli/internal/render"
)

var reportIDRe = regexp.MustCompile(`^\d+$`)

// runConfirm starts a review held over the organization's review function
// cap, through the route the app's Confirm button uses. It spends the
// organization's money, so on a terminal it asks first.
func runConfirm(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("abstr review confirm", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	fs.Usage = func() { printUsage(os.Stderr) }

	var opts runOptions
	var yes bool
	fs.StringVar(&opts.workspace, "w", "", "workspace slug")
	fs.StringVar(&opts.workspace, "workspace", "", "workspace slug")
	fs.StringVar(&opts.configPath, "config", "", "config file path")
	fs.StringVar(&opts.apiURL, "api-url", "", "API base URL")
	fs.BoolVar(&yes, "yes", false, "confirm without asking")

	targets, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if len(targets) > 1 || (len(targets) == 1 && !reportIDRe.MatchString(targets[0])) {
		fmt.Fprintln(os.Stderr, "abstr: review confirm takes one review id, or none to confirm the current branch's review")
		return exitUsage
	}
	if !yes && !render.IsTerminal(os.Stdin) {
		fmt.Fprintln(os.Stderr, "abstr: confirming spends your organization's usage; pass --yes to confirm without a prompt")
		return exitUsage
	}

	env, err := ensureConfigured(ctx, opts, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, "abstr: "+err.Error())
		return exitCodeFor(err)
	}
	var reportID string
	if len(targets) == 1 {
		reportID = targets[0]
	} else {
		repository, branch, err := currentBranch()
		if err != nil {
			env.render.Errorf("abstr: %s; pass the review id", err.Error())
			return exitUsage
		}
		reportID, err = heldBranchReview(ctx, env.client, env.workspace, repository, branch)
		if err != nil {
			return reportRunError(ctx, env, err)
		}
	}

	page, err := env.client.Review(ctx, env.workspace, reportID)
	if err != nil {
		return reportRunError(ctx, env, confirmError(err, reportID))
	}
	hold := page.Review.Hold
	if hold == nil || !hold.Waiting {
		env.render.Errorf("abstr: %s", notWaiting(reportID, hold))
		return exitRuntime
	}
	if hold.RunID == 0 {
		env.render.Errorf("abstr: could not read which run of review %s waits; try again", reportID)
		return exitRuntime
	}
	if !yes {
		answer, err := promptLine(fmt.Sprintf("Review %s has %s. Confirming spends your organization's usage. Confirm? [y/N] ", reportID, holdReason(*hold)))
		if err != nil {
			return reportRunError(ctx, env, err)
		}
		if a := strings.ToLower(answer); a != "y" && a != "yes" {
			env.render.Info("Not confirmed.")
			return exitRuntime
		}
	}

	confirmed, err := env.client.ConfirmReview(ctx, env.workspace, reportID, hold.RunID)
	if err != nil {
		return reportRunError(ctx, env, confirmError(err, reportID))
	}
	if !confirmed {
		env.render.Errorf("abstr: %s", notWaiting(reportID, nil))
		return exitRuntime
	}
	fmt.Println("Confirmed review " + reportID + "; it runs now.")
	env.render.Info("Follow it with: abstr review --follow " + reportID)
	return exitOK
}

// heldBranchReview is the branch's one review that waits for confirmation.
func heldBranchReview(ctx context.Context, client *apiclient.Client, workspace, repository, branch string) (string, error) {
	reviews, err := branchReviews(ctx, client, workspace, repository, branch)
	if err != nil {
		return "", err
	}
	var held []string
	for _, review := range reviews {
		if review.Held() {
			held = append(held, review.ID)
		}
	}
	switch len(held) {
	case 0:
		return "", fmt.Errorf("no review of %s is waiting for confirmation", branch)
	case 1:
		return held[0], nil
	}
	return "", fmt.Errorf("reviews %s of %s are waiting for confirmation; pass the one to confirm", strings.Join(held, ", "), branch)
}

// notWaiting says the review has nothing to confirm, and who confirmed it
// when the hold says.
func notWaiting(reportID string, hold *apiclient.ReviewHold) string {
	if hold != nil && hold.ConfirmedBy != "" {
		return "review " + reportID + " was already confirmed by " + plain(hold.ConfirmedBy)
	}
	return "review " + reportID + " is not waiting for confirmation"
}

// confirmError passes the server's refusals on as it words them: not an
// editor or admin, the pull request closed, the usage limit reached.
func confirmError(err error, reportID string) error {
	var apiErr *apiclient.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	if apiErr.Code != "" {
		return errors.New(plain(apiErr.Message))
	}
	if apiErr.Status == http.StatusNotFound {
		return fmt.Errorf("no review %s in this workspace", reportID)
	}
	return err
}
