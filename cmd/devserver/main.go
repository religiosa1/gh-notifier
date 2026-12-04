// Command devserver runs the app locally without an OIDC provider.
// Its login page lets you sign in as anyone, so it refuses to listen on
// anything but loopback. Never deploy it.
//
// It polls GitHub for real (GHN_GITHUB_TOKEN is required). Without a
// configured notifier, notifications are only logged.
package main

import (
	"cmp"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/config"
	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/notify"
	"github.com/religiosa1/gh-notifier/internal/reqlog"
	"github.com/religiosa1/gh-notifier/internal/store"
	"github.com/religiosa1/gh-notifier/internal/watcher"
	"github.com/religiosa1/gh-notifier/internal/web"
)

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <title>Dev login</title>
  <link rel="icon" href="/static/favicon.svg" type="image/svg+xml">
  <link rel="stylesheet" href="/static/app.css">
</head>
<body>
<main>
  <h1>Dev login</h1>
  <p>Development server: no real authentication.</p>
  <form method="post" action="/auth/login">
    <input type="hidden" name="next" value="{{.}}">
    <p><label for="name">Name</label></p>
    <p><input id="name" name="name" value="Dev" required></p>
    <button type="submit" class="primary">Log in</button>
  </form>
</main>
</body>
</html>`))

// logNotifier stands in for a real notifier.
type logNotifier struct{}

func (logNotifier) Name() string { return "log" }

func (logNotifier) Notify(_ context.Context, n notify.Notification) error {
	slog.Info("notification", "key", n.Key, "kind", n.Kind, "url", n.URL, "lines", n.Lines)
	return nil
}

func main() {
	if err := run(); err != nil {
		slog.Error("fatal error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	listenAddr := cmp.Or(os.Getenv("GHN_LISTEN_ADDR"), "127.0.0.1:8080")
	dbPath := cmp.Or(os.Getenv("GHN_DB_PATH"), "dev.db")
	if !isLoopback(listenAddr) {
		return fmt.Errorf("devserver only listens on loopback, got %q", listenAddr)
	}
	watcherCfg, err := config.LoadWatcher()
	if err != nil {
		return err
	}
	if len(watcherCfg.Notifier) == 0 {
		watcherCfg.Notifier = notify.Multi{logNotifier{}}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	sessions := auth.NewSessions(db, false)
	w := watcher.New(db, github.New(watcherCfg.GitHubToken), watcherCfg.Notifier)
	app, err := web.New(db, w)
	if err != nil {
		return err
	}
	go w.Run(ctx)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", func(w http.ResponseWriter, r *http.Request) {
		if err := loginPage.Execute(w, r.URL.Query().Get("next")); err != nil {
			reqlog.From(r.Context()).Error("error rendering login page", "err", err)
		}
	})
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimSpace(r.PostFormValue("name"))
		if name == "" {
			http.Error(w, "name is required", http.StatusBadRequest)
			return
		}
		user, err := db.UpsertUser("dev:"+name, name)
		if err != nil {
			reqlog.From(r.Context()).Error("error creating dev user", "err", err)
			http.Error(w, "error creating user", http.StatusInternalServerError)
			return
		}
		sessions.Start(w, r, user, "", r.PostFormValue("next"))
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		sessions.End(w, r)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	app.Register(mux)

	slog.Warn("DEV SERVER: anyone can log in as anyone", "addr", "http://"+listenAddr, "db", dbPath)
	server := &http.Server{Addr: listenAddr, Handler: web.Handler(sessions, mux)}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	if err := server.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
