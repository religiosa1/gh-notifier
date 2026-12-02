package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/config"
	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/store"
	"github.com/religiosa1/gh-notifier/internal/version"
	"github.com/religiosa1/gh-notifier/internal/watcher"
	"github.com/religiosa1/gh-notifier/internal/web"
)

func main() {
	var showVersion bool
	flag.BoolVar(&showVersion, "version", false, "show version information and exit")
	flag.BoolVar(&showVersion, "v", false, "shorthand for -version")
	flag.Parse()
	if showVersion {
		fmt.Println(version.String())
		return
	}

	if err := run(); err != nil {
		slog.Error("fatal error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	sessions := auth.NewSessions(db, strings.HasPrefix(cfg.Auth.BaseURL, "https://"))
	authn, err := auth.New(ctx, cfg.Auth, db, sessions)
	if err != nil {
		return err
	}
	w := watcher.New(db, github.New(cfg.Watcher.GitHubToken), cfg.Watcher.Notifier)
	app, err := web.New(db, w)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", authn.Login)
	mux.HandleFunc("GET /auth/callback", authn.Callback)
	mux.HandleFunc("POST /auth/logout", authn.Logout)
	mux.HandleFunc("POST /auth/backchannel-logout", authn.BackchannelLogout)
	app.Register(mux)

	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           web.Handler(sessions, mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second, // watching waits for GitHub
		IdleTimeout:       2 * time.Minute,
	}

	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		w.Run(ctx)
	}()

	serveErr := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.ListenAddr, "notifiers", w.NotifierNames(), "version", version.String())
		serveErr <- server.ListenAndServe()
	}()

	select {
	case err := <-serveErr:
		stop()
		<-watcherDone
		return err
	case <-ctx.Done():
	}
	slog.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = server.Shutdown(shutdownCtx)
	// The DB is closed on return, so the watcher must be done with it first.
	<-watcherDone
	return err
}
