// Package github talks to the GitHub GraphQL API.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	endpoint = "https://api.github.com/graphql"
	// BatchSize is how many items one poll query fetches.
	BatchSize = 50
)

var (
	ErrNotFound   = errors.New("issue or pull request not found")
	ErrInvalidRef = errors.New("not an issue/PR reference (use a URL or owner/repo#123)")
)

type Client struct {
	Endpoint string // GraphQL URL; tests point it at a fake server
	token    string
	http     *http.Client
}

func New(token string) *Client {
	return &Client{Endpoint: endpoint, token: token, http: &http.Client{Timeout: 30 * time.Second}}
}

type gqlError struct {
	Type    string `json:"type"`
	Path    []any  `json:"path"`
	Message string `json:"message"`
}

// query runs a GraphQL query. GraphQL reports partial failures (e.g. one
// missing node) next to the data, so errors are only fatal without data.
func (c *Client) query(ctx context.Context, query string, variables map[string]any) (map[string]json.RawMessage, []gqlError, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, nil, fmt.Errorf("github: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(excerpt)))
	}
	var response struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []gqlError                 `json:"errors"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, nil, fmt.Errorf("github: decoding response: %w", err)
	}
	if response.Data == nil {
		return nil, nil, fmt.Errorf("github: GraphQL errors: %+v", response.Errors)
	}
	return response.Data, response.Errors, nil
}

var refRe = regexp.MustCompile(`^(?:https?://github\.com/)?([\w.-]+)/([\w.-]+)(?:#|/(?:issues|pull)/)(\d+)`)

// ParseRef parses an issue/PR URL or an owner/repo#123 reference.
func ParseRef(ref string) (owner, repo string, number int, err error) {
	match := refRe.FindStringSubmatch(strings.TrimSpace(ref))
	if match == nil {
		return "", "", 0, fmt.Errorf("%w: %q", ErrInvalidRef, ref)
	}
	number, err = strconv.Atoi(match[3])
	return match[1], match[2], number, err
}

// Fetch looks up one issue or PR; its timeline is empty, as it's fetched
// since now.
func (c *Client) Fetch(ctx context.Context, owner, repo string, number int) (*Node, error) {
	q := "query($owner: String!, $repo: String!, $number: Int!, $since: DateTime!) {" +
		" repository(owner: $owner, name: $repo) { issueOrPullRequest(number: $number) {" +
		strings.ReplaceAll(itemSelection, "$SINCE", "$since") + "} } }"
	data, _, err := c.query(ctx, q, map[string]any{
		"owner": owner, "repo": repo, "number": number, "since": time.Now().UTC(),
	})
	if err != nil {
		return nil, err
	}
	var result struct {
		Repository *struct {
			IssueOrPullRequest *Node `json:"issueOrPullRequest"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(data["repository"], &result.Repository); err != nil {
		return nil, fmt.Errorf("github: decoding repository: %w", err)
	}
	if result.Repository == nil || result.Repository.IssueOrPullRequest == nil {
		return nil, ErrNotFound
	}
	return result.Repository.IssueOrPullRequest, nil
}

// PollItem is one item to poll, with activity fetched from Since.
type PollItem struct {
	NodeID string
	Since  time.Time
}

// PollResult is a polled item: Node is nil if it wasn't returned, Gone
// tells whether that's because it no longer exists (or isn't accessible),
// as opposed to a transient error.
type PollResult struct {
	Node *Node
	Gone bool
}

// Poll fetches up to BatchSize items in one query. Returns the token owner's
// login too, so their own activity can be skipped.
func (c *Client) Poll(ctx context.Context, items []PollItem) (viewer string, results []PollResult, err error) {
	varDefs := make([]string, len(items))
	aliases := make([]string, len(items))
	variables := map[string]any{}
	for i, item := range items {
		varDefs[i] = fmt.Sprintf("$id%d: ID!, $since%d: DateTime!", i, i)
		aliases[i] = fmt.Sprintf("n%d: node(id: $id%d) { %s }",
			i, i, strings.ReplaceAll(itemSelection, "$SINCE", fmt.Sprintf("$since%d", i)))
		variables[fmt.Sprintf("id%d", i)] = item.NodeID
		variables[fmt.Sprintf("since%d", i)] = item.Since.UTC()
	}
	q := fmt.Sprintf("query(%s) { viewer { login } %s }", strings.Join(varDefs, ", "), strings.Join(aliases, "\n"))
	data, gqlErrors, err := c.query(ctx, q, variables)
	if err != nil {
		return "", nil, err
	}

	var v struct{ Login string }
	if err := json.Unmarshal(data["viewer"], &v); err != nil {
		return "", nil, fmt.Errorf("github: decoding viewer: %w", err)
	}
	notFound := map[string]bool{}
	for _, e := range gqlErrors {
		if e.Type == "NOT_FOUND" && len(e.Path) > 0 {
			if alias, ok := e.Path[0].(string); ok {
				notFound[alias] = true
			}
		}
	}
	results = make([]PollResult, len(items))
	for i := range items {
		alias := fmt.Sprintf("n%d", i)
		var node *Node
		if raw, ok := data[alias]; ok {
			if err := json.Unmarshal(raw, &node); err != nil {
				return "", nil, fmt.Errorf("github: decoding %s: %w", alias, err)
			}
		}
		results[i] = PollResult{Node: node, Gone: node == nil && notFound[alias]}
	}
	return v.Login, results, nil
}
