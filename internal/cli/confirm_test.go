package cli

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/abstraction-dev/cli/internal/apiclient"
)

// The branch's held review is picked among this repository's PR reviews and
// the caller's pre-reviews of it; one that isn't held, or is another
// repository's, is never picked.
func TestHeldBranchReview(t *testing.T) {
	branches := `[{"id":"14","repositoryName":"acme/web","prHeadRef":"feature","reportType":"BRANCH","status":"AWAITING_CONFIRMATION"},{"id":"13","repositoryName":"acme/api","prHeadRef":"feature","reportType":"BRANCH","status":"COMPLETED"}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/workspaces/ws/pr-reviews":
			w.Write([]byte(`{"reviews":[
				{"id":"90","repositoryName":"acme/other","prHeadRef":"feature","reportType":"PR","status":"AWAITING_CONFIRMATION"},
				{"id":"41","repositoryName":"acme/api","prHeadRef":"feature","reportType":"PR","status":"AWAITING_CONFIRMATION"}]}`))
		case "/api/workspaces/ws/branch-reviews":
			w.Write([]byte(`{"reviews":` + branches + `}`))
		default:
			t.Errorf("read %s", r.URL.Path)
		}
	}))
	defer server.Close()
	client := apiclient.New(server.URL, "k")

	if got, err := heldBranchReview(context.Background(), client, "ws", "acme/api", "feature"); err != nil || got != "41" {
		t.Fatalf("got %q %v, want 41", got, err)
	}
	if _, err := heldBranchReview(context.Background(), client, "ws", "acme/lib", "feature"); err == nil || !strings.Contains(err.Error(), "no review of feature is waiting") {
		t.Fatalf("got %v, want none waiting", err)
	}

	if got, err := heldBranchReview(context.Background(), client, "ws", "acme/web", "feature"); err != nil || got != "14" {
		t.Fatalf("got %q %v, want 14", got, err)
	}

	branches = `[{"id":"13","repositoryName":"acme/api","prHeadRef":"feature","reportType":"BRANCH","status":"AWAITING_CONFIRMATION"}]`
	if _, err := heldBranchReview(context.Background(), client, "ws", "acme/api", "feature"); err == nil || !strings.Contains(err.Error(), "reviews 41, 13 of feature") {
		t.Fatalf("got %v, want both named", err)
	}
}

// A refusal the server names is passed on in its words alone; a hidden
// review reads as one not in the workspace.
func TestConfirmError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&apiclient.APIError{Status: http.StatusForbidden, Message: "Only an editor or admin can confirm a review.", Code: "NOT_ALLOWED"}, "Only an editor or admin can confirm a review."},
		{&apiclient.APIError{Status: http.StatusConflict, Message: "The pull request is closed.", Code: "PR_CLOSED"}, "The pull request is closed."},
		{&apiclient.APIError{Status: http.StatusBadRequest, Message: "Usage limit\x1b[2J reached.", Code: "USAGE_LIMIT"}, "Usage limit reached."},
		{&apiclient.APIError{Status: http.StatusNotFound, Message: "Not Found"}, "no review 41 in this workspace"},
		{&apiclient.APIError{Status: http.StatusInternalServerError, Message: "boom"}, "boom (HTTP 500)"},
		{errors.New("dial"), "dial"},
	} {
		err := confirmError(tc.err, "41")
		if err.Error() != tc.want {
			t.Errorf("%v: got %q, want %q", tc.err, err, tc.want)
		}
		if code := exitCodeFor(err); code == exitAuth {
			t.Errorf("%v: exits as an auth failure", tc.err)
		}
	}
}

func TestNotWaiting(t *testing.T) {
	if got := notWaiting("41", &apiclient.ReviewHold{ConfirmedBy: "octocat"}); got != "review 41 was already confirmed by octocat" {
		t.Errorf("got %q", got)
	}
	if got := notWaiting("41", nil); got != "review 41 is not waiting for confirmation" {
		t.Errorf("got %q", got)
	}
}
