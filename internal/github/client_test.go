package github

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestQueryLogging(t *testing.T) {
	var logs bytes.Buffer
	defaultLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(defaultLogger) })

	response, status := "", http.StatusOK
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, response)
	}))
	t.Cleanup(server.Close)
	client := New("token")
	client.Endpoint = server.URL
	items := []PollItem{{NodeID: "I_1", Key: "o/r#1"}, {NodeID: "I_2", Key: "o/r#2"}}

	response = `{"data": {"viewer": {"login": "me"}, "n0": null, "n1": null},
		"errors": [{"type": "NOT_FOUND", "path": ["n1"], "message": "Could not resolve"}]}`
	if _, _, err := client.Poll(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	line := logs.String()
	for _, want := range []string{
		"level=WARN", `msg="github query"`, "op=poll", `items="[o/r#1 o/r#2]"`, "status=200", "duration=",
		`graphql_errors="[o/r#2: NOT_FOUND: Could not resolve]"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("poll log lacks %s: %s", want, line)
		}
	}

	logs.Reset()
	response, status = `{"message": "Bad credentials"}`, http.StatusUnauthorized
	if _, err := client.Fetch(context.Background(), "o", "r", 7); err == nil {
		t.Fatal("no error on 401")
	}
	line = logs.String()
	for _, want := range []string{"level=WARN", "op=fetch", "items=[o/r#7]", "status=401", "Bad credentials"} {
		if !strings.Contains(line, want) {
			t.Errorf("fetch log lacks %s: %s", want, line)
		}
	}

	logs.Reset()
	server.Close() // connection refused: no status
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := client.Fetch(ctx, "o", "r", 7); err == nil {
		t.Fatal("no error without a server")
	}
	if line := logs.String(); !strings.Contains(line, "status=0") || !strings.Contains(line, "err=") {
		t.Errorf("transport error log: %s", line)
	}
}
