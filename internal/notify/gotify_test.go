package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGotify(t *testing.T) {
	var got struct {
		Title    string `json:"title"`
		Message  string `json:"message"`
		Priority int    `json:"priority"`
	}
	var key string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/message" {
			http.NotFound(w, r)
			return
		}
		key = r.Header.Get("X-Gotify-Key")
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()

	err := NewGotify(server.URL+"/", "app-token", 7).Notify(context.Background(), Notification{
		Key:       "o/r#1",
		Kind:      "PR",
		ItemTitle: "Fix the thing",
		URL:       "https://github.com/o/r/pull/1",
		Lines:     []string{"alice: hi", "merged by bob"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if key != "app-token" || got.Title != "PR: o/r#1" || got.Priority != 7 {
		t.Errorf("got key %q, title %q, priority %d", key, got.Title, got.Priority)
	}
	want := "[Fix the thing](https://github.com/o/r/pull/1)\n\nalice\\: hi\n\nmerged by bob"
	if got.Message != want {
		t.Errorf("message = %q, want %q", got.Message, want)
	}

	if err := NewGotify(server.URL+"/nope", "t", 0).Notify(context.Background(), Notification{}); err == nil {
		t.Error("expected an error for a non-200 response")
	}
}

func TestEscapeMarkdown(t *testing.T) {
	got := escapeMarkdown("![x](http://e/a.png) *b* <i>")
	want := `\!\[x\]\(http\:\/\/e\/a\.png\) \*b\* \<i\>`
	if got != want {
		t.Errorf("escapeMarkdown = %q, want %q", got, want)
	}
}
