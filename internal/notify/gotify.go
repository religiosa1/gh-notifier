package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type Gotify struct {
	url      string
	token    string
	priority int
	http     *http.Client
}

// NewGotify sends to a Gotify server; token is an application token.
func NewGotify(url, token string, priority int) *Gotify {
	return &Gotify{
		url:      strings.TrimSuffix(url, "/"),
		token:    token,
		priority: priority,
		http:     &http.Client{Timeout: 15 * time.Second},
	}
}

func (g *Gotify) Name() string { return "gotify" }

func (g *Gotify) Notify(ctx context.Context, n Notification) error {
	title, message := formatGotify(n)
	extras := map[string]any{"client::display": map[string]any{"contentType": "text/markdown"}}
	if n.URL != "" {
		extras["client::notification"] = map[string]any{"click": map[string]any{"url": n.URL}}
	}
	body, err := json.Marshal(map[string]any{
		"title":    title,
		"message":  message,
		"priority": g.priority,
		"extras":   extras,
	})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url+"/message", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Gotify-Key", g.token)
	resp, err := g.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		excerpt, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(excerpt)))
	}
	return nil
}

func formatGotify(n Notification) (title, message string) {
	parts := make([]string, 0, len(n.Lines)+1)
	if n.URL != "" {
		parts = append(parts, "["+escapeMarkdown(n.ItemTitle)+"]("+n.URL+")")
	}
	for _, line := range n.Lines {
		parts = append(parts, escapeMarkdown(line))
	}
	title = n.Key
	if n.Kind != "" {
		title = n.Kind + ": " + n.Key
	}
	// Paragraph per line: single newlines collapse in markdown.
	return title, strings.Join(parts, "\n\n")
}

var markdownSpecial = regexp.MustCompile("([!-/:-@\\[-`{-~])") // all ASCII punctuation

// escapeMarkdown neutralizes user text: e.g. ![](url) images get fetched on
// view, leaking the IP.
func escapeMarkdown(text string) string {
	return markdownSpecial.ReplaceAllString(text, `\$1`)
}
