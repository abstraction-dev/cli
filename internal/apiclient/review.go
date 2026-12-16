package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
)

// ReportTypeBranch is a PRReview's ReportType for a pre-review of a branch
// that has no pull request yet.
const ReportTypeBranch = "BRANCH"

// StartReviewRequest names a review from a checkout: a pull request by its
// URL, or a branch by its repository (owner/name). Title and Description state
// a pre-review's intent as a pull request's would.
type StartReviewRequest struct {
	PRURL       string `json:"prUrl,omitempty"`
	Repository  string `json:"repository,omitempty"`
	Branch      string `json:"branch,omitempty"`
	BaseBranch  string `json:"baseBranch,omitempty"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
}

// StartedReview is the review a start launched. Deferred means it waits for
// its head to be indexed and has no report to follow yet.
type StartedReview struct {
	ReportID string `json:"reportId"`
	Deferred bool   `json:"deferred"`
}

// ReviewProgress is one snapshot of a running review: its phases in order
// and the headline of the one under way.
type ReviewProgress struct {
	// State is running until the review finishes, then completed, failed or
	// cancelled.
	State    string       `json:"state"`
	Headline string       `json:"headline"`
	Fraction float64      `json:"fraction"`
	Steps    []ReviewStep `json:"steps"`
	// Raw is the snapshot as the server sent it.
	Raw json.RawMessage `json:"-"`
}

// ReviewStep is one phase of a review (queued, packages, builds, review or
// checks), or one of the review job's own steps. Done and Total count its
// work when it has a count.
type ReviewStep struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	Detail string `json:"detail"`
	// State is pending, running, completed, skipped or failed.
	State    string       `json:"state"`
	Done     *int64       `json:"done,string"`
	Total    *int64       `json:"total,string"`
	Substeps []ReviewStep `json:"substeps"`
}

// ReviewFinished is how a followed review ended.
type ReviewFinished struct {
	Status       string `json:"status"`
	Verdict      string `json:"verdict"`
	OpenFindings int    `json:"openFindings"`
	URL          string `json:"url"`
	// Raw is the event as the server sent it.
	Raw json.RawMessage `json:"-"`
}

// ReviewIssue is one finding of a review.
type ReviewIssue struct {
	// IssueID names the issue, as the app, Astrid and MCP's issue_id do. The
	// API sends it as commentId.
	IssueID     string `json:"issueId"`
	Severity    string `json:"severity"`
	Title       string `json:"title"`
	Category    string `json:"category"`
	Function    string `json:"function"`
	Description string `json:"description"`
	FilePath    string `json:"filePath"`
	StartLine   int    `json:"startLine"`
	// State is ACTIVE while the latest run still reports the finding.
	State     string `json:"state"`
	PreReview bool   `json:"preReview"`
	HiddenBy  string `json:"hiddenByInsightId"`
	// Verdict is how the finding was last ruled on; "" reads as open.
	Verdict       string `json:"verdict"`
	VerdictBy     string `json:"verdictBy"`
	VerdictReason string `json:"verdictReason"`
}

// UnmarshalJSON reads the API's commentId into IssueID.
func (i *ReviewIssue) UnmarshalJSON(data []byte) error {
	type fields ReviewIssue
	var wire struct {
		fields
		CommentID string `json:"commentId"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*i = ReviewIssue(wire.fields)
	i.IssueID = wire.CommentID
	return nil
}

// Open reports whether the finding is one the review currently raises: still
// reported, not hidden, and not left over from before its PR opened.
func (i ReviewIssue) Open() bool {
	return i.State == "ACTIVE" && !i.PreReview && i.HiddenBy == ""
}

// ReviewPage is a review as its page in the app reads it: the review and
// every finding any of its runs raised, in rank order.
type ReviewPage struct {
	Review PRReview      `json:"review"`
	Issues []ReviewIssue `json:"issues"`
}

type confirmRequest struct {
	RunID int64 `json:"runId,string"`
}

type confirmResponse struct {
	Confirmed bool `json:"confirmed"`
}

// Ruling is a verdict on one issue. DuplicateOf names the original of a
// duplicate and is set only for one.
type Ruling struct {
	Verdict     string `json:"verdict"`
	Reason      string `json:"reason,omitempty"`
	DuplicateOf string `json:"originalCommentId,omitempty"`
}

type rulingResponse struct {
	Issue *ReviewIssue `json:"issue"`
}

// StartReview starts a review in the workspace.
func (c *Client) StartReview(ctx context.Context, workspace string, start StartReviewRequest) (StartedReview, error) {
	var out StartedReview
	err := c.postJSON(ctx, c.workspaceURL(workspace, "/reviews"), start, &out)
	return out, err
}

// BranchReviews lists the caller's open pre-reviews in the workspace. A
// workspace without pre-reviews has none.
func (c *Client) BranchReviews(ctx context.Context, workspace string) ([]PRReview, error) {
	var out listPRReviewsResponse
	err := c.getJSON(ctx, c.workspaceURL(workspace, "/branch-reviews"), &out)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil, nil
	}
	return out.Reviews, err
}

// Review reads a review and its findings.
func (c *Client) Review(ctx context.Context, workspace, reportID string) (ReviewPage, error) {
	var out ReviewPage
	err := c.getJSON(ctx, c.workspaceURL(workspace, "/pr-reviews/"+url.PathEscape(reportID)), &out)
	return out, err
}

// ReviewIssues lists a review's findings, in rank order.
func (c *Client) ReviewIssues(ctx context.Context, workspace, reportID string) ([]ReviewIssue, error) {
	page, err := c.Review(ctx, workspace, reportID)
	return page.Issues, err
}

// ConfirmReview starts the held review's run runID, as the app's Confirm
// button does: false when that run no longer waits. Other refusals are an
// *APIError whose Code names the reason.
func (c *Client) ConfirmReview(ctx context.Context, workspace, reportID string, runID int64) (bool, error) {
	var out confirmResponse
	err := c.postJSON(ctx, c.workspaceURL(workspace, "/pr-reviews/"+url.PathEscape(reportID)+"/confirm"), confirmRequest{RunID: runID}, &out)
	return out.Confirmed, err
}

// RuleOnIssue rules on an issue as the caller, as a click in the app
// does, and returns the issue as the ruling left it, nil when the server
// could not read it back.
func (c *Client) RuleOnIssue(ctx context.Context, workspace, reportID, issueID string, ruling Ruling) (*ReviewIssue, error) {
	path := "/pr-reviews/" + url.PathEscape(reportID) + "/findings/" + url.PathEscape(issueID) + "/verdict"
	var out rulingResponse
	err := c.postJSON(ctx, c.workspaceURL(workspace, path), ruling, &out)
	return out.Issue, err
}

// FollowReview delivers each snapshot of the review's progress to onProgress
// until it finishes, and returns how it ended.
func (c *Client) FollowReview(ctx context.Context, workspace, reportID string, onProgress func(ReviewProgress)) (ReviewFinished, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.workspaceURL(workspace, "/pr-reviews/"+url.PathEscape(reportID)+"/progress"), nil)
	if err != nil {
		return ReviewFinished{}, err
	}
	req.Header.Set("Accept", "text/event-stream")
	c.auth(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ReviewFinished{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ReviewFinished{}, errorFrom(resp)
	}

	r := newSSEReader(resp.Body)
	for {
		ev, err := r.next()
		if errors.Is(err, io.EOF) {
			return ReviewFinished{}, errors.New("the progress stream ended before the review finished")
		}
		if err != nil {
			return ReviewFinished{}, err
		}
		switch ev.Type {
		case "progress":
			progress := ReviewProgress{Raw: json.RawMessage(ev.Data)}
			if json.Unmarshal(progress.Raw, &progress) == nil {
				onProgress(progress)
			}
		case "finished":
			finished := ReviewFinished{Raw: json.RawMessage(ev.Data)}
			return finished, json.Unmarshal(finished.Raw, &finished)
		}
	}
}
