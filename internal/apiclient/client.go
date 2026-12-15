// Package apiclient is the HTTP + SSE client for the Abstraction backend's CLI
// endpoints.
package apiclient

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Client talks to the backend over HTTP, authenticated with an API key.
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

// New builds a Client. It sets no client-side timeout — callers bound requests
// via context (the backend caps a run at 5 minutes).
func New(baseURL, apiKey string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTP:    &http.Client{},
	}
}

// Workspaces lists the authenticated user's workspaces.
func (c *Client) Workspaces(ctx context.Context) ([]Workspace, error) {
	var out listWorkspacesResponse
	err := c.getJSON(ctx, c.BaseURL+"/api/workspaces", &out)
	return out.Workspaces, err
}

// PRReviews lists the pull-request reviews (diff reports) for a workspace,
// newest first; a non-empty search keeps those whose title, author or
// branches contain it.
func (c *Client) PRReviews(ctx context.Context, workspace, search string) ([]PRReview, error) {
	u := c.workspaceURL(workspace, "/pr-reviews")
	if search != "" {
		u += "?" + url.Values{"q": {search}}.Encode()
	}
	var out listPRReviewsResponse
	err := c.getJSON(ctx, u, &out)
	return out.Reviews, err
}

// ListChats lists the workspace's stored conversations, newest first. The backend
// lists the ones a person browses — chats opened in the app and the ones the CLI
// started — so both surfaces offer the same conversations.
func (c *Client) ListChats(ctx context.Context, workspace string) ([]Chat, error) {
	var out listChatsResponse
	err := c.getJSON(ctx, c.workspaceURL(workspace, "/chats"), &out)
	return out.Chats, err
}

// GetChat loads one conversation with its full message history, oldest exchange
// first. The slug identifies the conversation on its own, so no workspace is
// needed.
func (c *Client) GetChat(ctx context.Context, chatSlug string) (ChatWithMessages, error) {
	var out getChatResponse
	err := c.getJSON(ctx, c.BaseURL+"/api/chats/"+url.PathEscape(chatSlug), &out)
	return out.Chat, err
}

// AskBuffered runs one ask and returns the whole formatted answer, plus the
// conversation it ran in.
func (c *Client) AskBuffered(ctx context.Context, req AskRequest) (AskResult, error) {
	req.Stream = false
	resp, err := c.postAsk(ctx, req)
	if err != nil {
		return AskResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return AskResult{}, errorFrom(resp)
	}

	var out askResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return AskResult{}, err
	}
	return AskResult{Answer: out.Answer, ChatSlug: out.ChatSlug}, nil
}

// AskStream runs one ask and delivers formatted output/status frames to h as
// they arrive. A streamed `error` frame is returned as an *APIError.
func (c *Client) AskStream(ctx context.Context, req AskRequest, h StreamHandlers) error {
	req.Stream = true
	resp, err := c.postAsk(ctx, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return errorFrom(resp)
	}

	r := newSSEReader(resp.Body)
	for {
		ev, err := r.next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		switch ev.Type {
		case "stream_end":
			return nil
		case "conversation":
			var c conversationFrame
			if json.Unmarshal([]byte(ev.Data), &c) == nil && c.ChatSlug != "" && h.OnConversation != nil {
				h.OnConversation(c.ChatSlug)
			}
		case "output":
			var o outputFrame
			if json.Unmarshal([]byte(ev.Data), &o) == nil && h.OnOutput != nil {
				h.OnOutput(o.Text)
			}
		case "status":
			var m messageFrame
			if json.Unmarshal([]byte(ev.Data), &m) == nil && h.OnStatus != nil {
				h.OnStatus(m.Message)
			}
		case "error":
			var m messageFrame
			_ = json.Unmarshal([]byte(ev.Data), &m)
			msg := m.Message
			if msg == "" {
				msg = "the agent run failed"
			}
			return &APIError{Message: msg}
		}
	}
}

func (c *Client) postAsk(ctx context.Context, req AskRequest) (*http.Response, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/cli/ask", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.auth(httpReq)
	return c.HTTP.Do(httpReq)
}

// getJSON GETs u and decodes its JSON reply into out.
func (c *Client) getJSON(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	return c.do(req, out)
}

// postJSON POSTs in as JSON to u and decodes its JSON reply into out.
func (c *Client) postJSON(ctx context.Context, u string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, out)
}

// do sends an authenticated request and decodes its JSON reply into out.
func (c *Client) do(req *http.Request, out any) error {
	c.auth(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return errorFrom(resp)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *Client) workspaceURL(workspace, path string) string {
	return c.BaseURL + "/api/workspaces/" + url.PathEscape(workspace) + path
}

func (c *Client) auth(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
}

// errorFrom reads a refusal's message, from its plain-text body or a JSON
// {"error", "message", "code"} one, whose message is written for the person
// and wins over the error's detail.
func errorFrom(resp *http.Response) error {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	apiErr := &APIError{Status: resp.StatusCode, Message: strings.TrimSpace(string(body))}
	var wrapped struct {
		Error   string `json:"error"`
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	if json.Unmarshal(body, &wrapped) == nil && (wrapped.Error != "" || wrapped.Message != "") {
		apiErr.Message, apiErr.Code = cmp.Or(wrapped.Message, wrapped.Error), wrapped.Code
	}
	if apiErr.Message == "" {
		apiErr.Message = http.StatusText(resp.StatusCode)
	}
	return apiErr
}
