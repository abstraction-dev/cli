package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestStartReview(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{"reportId":"41"}`))
	})

	started, err := client.StartReview(context.Background(), "ws", StartReviewRequest{Repository: "acme/api", Branch: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/api/workspaces/ws/reviews" || gotBody["repository"] != "acme/api" || gotBody["branch"] != "feature" || gotBody["prUrl"] != nil {
		t.Fatalf("request %s %v", gotPath, gotBody)
	}
	if started.ReportID != "41" || started.Deferred {
		t.Fatalf("started %+v", started)
	}
}

// Progress snapshots arrive in order, protojson's stringified int64 counts
// decode, and the finished event ends the follow.
func TestFollowReview(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/workspaces/ws/pr-reviews/41/progress" {
			t.Errorf("path %s", r.URL.Path)
		}
		fmt.Fprint(w, ": ping\n\n")
		fmt.Fprint(w, "event: progress\ndata: {\"state\":\"running\",\"headline\":\"Queued · waiting for a worker\"}\n\n")
		fmt.Fprint(w, "event: progress\ndata: {\"state\":\"running\",\"headline\":\"Reviewing\",\"fraction\":0.5,\"steps\":[{\"key\":\"review\",\"name\":\"Review\",\"state\":\"running\",\"done\":\"34\",\"total\":\"77\"}]}\n\n")
		fmt.Fprint(w, "event: finished\ndata: {\"status\":\"COMPLETED\",\"verdict\":\"FAIL\",\"openFindings\":2,\"url\":\"https://app/r/41\"}\n\n")
	})

	var headlines []string
	var review ReviewStep
	finished, err := client.FollowReview(context.Background(), "ws", "41", func(progress ReviewProgress) {
		headlines = append(headlines, progress.Headline)
		if len(progress.Steps) > 0 {
			review = progress.Steps[0]
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(headlines) != 2 || headlines[1] != "Reviewing" {
		t.Fatalf("headlines %q", headlines)
	}
	if review.Done == nil || *review.Done != 34 || *review.Total != 77 {
		t.Fatalf("review step %+v", review)
	}
	if finished.Status != "COMPLETED" || finished.Verdict != "FAIL" || finished.OpenFindings != 2 || string(finished.Raw) == "" {
		t.Fatalf("finished %+v", finished)
	}
}

func TestFollowReviewEndingEarlyIsAnError(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "event: progress\ndata: {\"state\":\"running\"}\n\n")
	})
	if _, err := client.FollowReview(context.Background(), "ws", "41", func(ReviewProgress) {}); err == nil {
		t.Fatal("a stream that ends before finished must fail")
	}
}

// A workspace without pre-reviews 404s its branch list, which reads as empty.
func TestBranchReviewsWithoutPreReviews(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	reviews, err := client.BranchReviews(context.Background(), "ws")
	if err != nil || len(reviews) != 0 {
		t.Fatalf("got %v, %v", reviews, err)
	}
}

func TestReviewIssueOpen(t *testing.T) {
	for _, tc := range []struct {
		issue ReviewIssue
		open  bool
	}{
		{ReviewIssue{State: "ACTIVE"}, true},
		{ReviewIssue{State: "RESOLVED"}, false},
		{ReviewIssue{State: "ACTIVE", PreReview: true}, false},
		{ReviewIssue{State: "ACTIVE", HiddenBy: "i1"}, false},
	} {
		if tc.issue.Open() != tc.open {
			t.Errorf("%+v open = %v", tc.issue, !tc.open)
		}
	}
}

// A ruling posts to the finding's verdict route, and a duplicate's original
// goes as originalCommentId.
func TestRuleOnIssue(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(`{"issue":{"commentId":"4211","state":"ACTIVE","verdict":"duplicate","verdictBy":"octocat"}}`))
	})

	issue, err := client.RuleOnIssue(context.Background(), "ws", "41", "4211", Ruling{Verdict: "duplicate", DuplicateOf: "4200"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "POST /api/workspaces/ws/pr-reviews/41/findings/4211/verdict" || gotBody["verdict"] != "duplicate" || gotBody["originalCommentId"] != "4200" || gotBody["reason"] != nil {
		t.Fatalf("request %s %v", gotPath, gotBody)
	}
	if issue == nil || issue.IssueID != "4211" || issue.Verdict != "duplicate" || issue.VerdictBy != "octocat" {
		t.Fatalf("issue %+v", issue)
	}
}

// A 400's JSON body reads as its message.
func TestRuleOnIssueRefused(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"issue #4211 is from before the pull request opened: invalid ruling"}`))
	})
	_, err := client.RuleOnIssue(context.Background(), "ws", "41", "4211", Ruling{Verdict: "fixed"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Message != "issue #4211 is from before the pull request opened: invalid ruling" {
		t.Fatalf("got %v", err)
	}
}

func TestPRReviewsSearch(t *testing.T) {
	var gotQuery string
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Write([]byte(`{"reviews":[]}`))
	})
	if _, err := client.PRReviews(context.Background(), "ws", "feat/x y"); err != nil || gotQuery != "q=feat%2Fx+y" {
		t.Fatalf("query %q %v", gotQuery, err)
	}
	if _, err := client.PRReviews(context.Background(), "ws", ""); err != nil || gotQuery != "" {
		t.Fatalf("query %q %v", gotQuery, err)
	}
}

// The API's commentId reads into IssueID, which is written back out as
// issueId, the name MCP uses.
func TestReviewIssueID(t *testing.T) {
	var issue ReviewIssue
	if err := json.Unmarshal([]byte(`{"commentId":"4211","title":"nil deref"}`), &issue); err != nil || issue.IssueID != "4211" || issue.Title != "nil deref" {
		t.Fatalf("got %+v %v", issue, err)
	}
	out, _ := json.Marshal(issue)
	var fields map[string]any
	json.Unmarshal(out, &fields)
	if fields["issueId"] != "4211" || fields["commentId"] != nil {
		t.Fatalf("got %s", out)
	}
}

// A held review reads its hold, with protojson's stringified run id; a list
// row without one has none.
func TestReviewHold(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces/ws/pr-reviews/41":
			w.Write([]byte(`{"review":{"id":"41","status":"AWAITING_CONFIRMATION","hold":{"functions":412,"cap":200,"waiting":true,"runId":"77"}},"issues":[{"commentId":"4211"}]}`))
		case "/api/workspaces/ws/pr-reviews":
			w.Write([]byte(`{"reviews":[{"id":"41","status":"AWAITING_CONFIRMATION","hold":{"functions":412,"cap":200,"waiting":true}},{"id":"42","status":"COMPLETED"}]}`))
		}
	})

	page, err := client.Review(context.Background(), "ws", "41")
	if err != nil {
		t.Fatal(err)
	}
	if hold := page.Review.Hold; !page.Review.Held() || hold == nil || *hold != (ReviewHold{Functions: 412, Cap: 200, Waiting: true, RunID: 77}) {
		t.Fatalf("review %+v hold %+v", page.Review, hold)
	}
	if len(page.Issues) != 1 || page.Issues[0].IssueID != "4211" {
		t.Fatalf("issues %+v", page.Issues)
	}

	reviews, err := client.PRReviews(context.Background(), "ws", "")
	if err != nil || len(reviews) != 2 || reviews[0].Hold == nil || reviews[0].Hold.RunID != 0 || reviews[1].Hold != nil || reviews[1].Held() {
		t.Fatalf("got %+v %v", reviews, err)
	}
}

// A confirmation posts the held run's id to the review's confirm route; a run
// that no longer waits answers confirmed false.
func TestConfirmReview(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	reply := `{"confirmed":true}`
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.Method + " " + r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		w.Write([]byte(reply))
	})

	confirmed, err := client.ConfirmReview(context.Background(), "ws", "41", 77)
	if err != nil || !confirmed {
		t.Fatalf("got %v %v", confirmed, err)
	}
	if gotPath != "POST /api/workspaces/ws/pr-reviews/41/confirm" || gotBody["runId"] != "77" {
		t.Fatalf("request %s %v", gotPath, gotBody)
	}

	reply = `{}`
	if confirmed, err := client.ConfirmReview(context.Background(), "ws", "41", 77); err != nil || confirmed {
		t.Fatalf("not waiting: got %v %v", confirmed, err)
	}
}

// A refusal reads as the message the server wrote for the person, with its
// reason as the code; the error's detail is the fallback.
func TestConfirmReviewRefused(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"usage limit reached for org 7","message":"Your organization has reached its usage limit.","code":"USAGE_LIMIT"}`))
	})
	_, err := client.ConfirmReview(context.Background(), "ws", "41", 77)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusBadRequest || apiErr.Message != "Your organization has reached its usage limit." || apiErr.Code != "USAGE_LIMIT" {
		t.Fatalf("got %#v", err)
	}
}
