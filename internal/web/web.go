// Package web holds HTTP handlers and HTML rendering.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/reqlog"
	"github.com/religiosa1/gh-notifier/internal/store"
	"github.com/religiosa1/gh-notifier/internal/version"
	"github.com/religiosa1/gh-notifier/internal/watcher"
)

//go:embed templates/*.tmpl
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

type Server struct {
	db      *store.DB
	watcher *watcher.Watcher
	version string
	pages   map[string]*template.Template
}

func New(db *store.DB, w *watcher.Watcher) (*Server, error) {
	pages, err := parseTemplates()
	if err != nil {
		return nil, err
	}
	return &Server{db: db, watcher: w, version: version.String(), pages: pages}, nil
}

// Handler wraps mux, holding the app and auth routes, in the request
// middleware. Static assets are served outside it: they need neither sessions
// nor request logs.
func Handler(sessions *auth.Sessions, mux *http.ServeMux) http.Handler {
	root := http.NewServeMux()
	root.Handle("GET /static/", http.StripPrefix("/static/", staticHandler()))
	root.Handle("/", reqlog.Handler(slog.Default(), http.NewCrossOriginProtection().Handler(sessions.LoadUser(mux))))
	return root
}

// staticHandler serves the embedded assets with content-hash ETags. Embedded
// files have no modification time, so without an ETag browsers can't
// revalidate and re-download every asset on each page load.
func staticHandler() http.Handler {
	static, _ := fs.Sub(staticFS, "static")
	etags := map[string]string{}
	// Embedded files are always readable, so a walk error can't happen.
	_ = fs.WalkDir(static, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(static, path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		etags[path] = `"` + hex.EncodeToString(sum[:8]) + `"`
		return nil
	})
	files := http.FileServerFS(static)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if etag, ok := etags[r.URL.Path]; ok {
			w.Header().Set("ETag", etag)
			// Revalidate each time: cheap 304s, and a new release shows up at once.
			w.Header().Set("Cache-Control", "no-cache")
		}
		files.ServeHTTP(w, r)
	})
}

// Register adds the app routes to mux. Everything needs a login.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.requireUser(s.watched))
	mux.HandleFunc("GET /archived", s.requireUser(s.archived))
	mux.HandleFunc("GET /items/{id}", s.requireUser(s.showItem))
	mux.HandleFunc("POST /items", s.requireUser(s.watch))
	mux.HandleFunc("POST /items/{id}/unwatch", s.requireUser(s.unwatch))
	mux.HandleFunc("POST /items/{id}/restore", s.requireUser(s.restore))
	mux.HandleFunc("GET /polls", s.requireUser(s.polls))
	mux.HandleFunc("GET /settings", s.requireUser(s.settings))
	mux.HandleFunc("POST /settings", s.requireUser(s.saveSettings))
	mux.HandleFunc("POST /settings/test-notification", s.requireUser(s.testNotification))
	// POST results render in place, leaving these URLs in the address bar
	// (htmx pushes them too); reloading them goes back to their page.
	mux.Handle("GET /items", http.RedirectHandler("/", http.StatusSeeOther))
	mux.Handle("GET /settings/test-notification", http.RedirectHandler("/settings", http.StatusSeeOther))
	mux.HandleFunc("/", s.requireUser(s.notFound))
}

func (s *Server) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) == nil {
			redirectToLogin(w, r)
			return
		}
		next(w, r)
	}
}

func redirectToLogin(w http.ResponseWriter, r *http.Request) {
	next := "/"
	if r.Method == http.MethodGet {
		next = r.URL.RequestURI()
	}
	loginURL := "/auth/login?next=" + url.QueryEscape(next)
	// htmx requests go through fetch(), which can't follow a redirect to the
	// external identity provider; ask htmx for a full navigation instead.
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", loginURL)
		return
	}
	http.Redirect(w, r, loginURL, http.StatusSeeOther)
}

// view is the data passed to every page template.
type view struct {
	User       *store.User
	Path       string // for marking the current page in the nav
	CurrentURL string
	Version    string
	Page       any
}

func parseTemplates() (map[string]*template.Template, error) {
	funcs := template.FuncMap{
		"datetime":        func(t time.Time) string { return t.Local().Format("2006-01-02 15:04") },
		"datetimeSeconds": func(t time.Time) string { return t.Local().Format("2006-01-02 15:04:05") },
		"icon":            icon,
		"initial":         initial,
		"lower":           strings.ToLower,
		// So the input's max matches server validation.
		"maxPollMinutes": func() int { return maxPollMinutes },
		"reason": func(r store.ArchiveReason) string {
			switch r {
			case store.ReasonManual:
				return "unwatched manually"
			case store.ReasonGone:
				return "gone from GitHub"
			}
			return string(r)
		},
	}
	layout, err := template.New("").Funcs(funcs).ParseFS(templatesFS, "templates/layout.tmpl")
	if err != nil {
		return nil, err
	}
	files, err := fs.Glob(templatesFS, "templates/*.tmpl")
	if err != nil {
		return nil, err
	}
	pages := map[string]*template.Template{}
	for _, file := range files {
		name := strings.TrimSuffix(strings.TrimPrefix(file, "templates/"), ".tmpl")
		if name == "layout" {
			continue
		}
		// Each page gets its own copy of the layout, so their blocks don't collide.
		page, err := template.Must(layout.Clone()).ParseFS(templatesFS, file)
		if err != nil {
			return nil, fmt.Errorf("parsing %s: %w", file, err)
		}
		pages[name] = page
	}
	return pages, nil
}

// icon renders a decorative symbol from the static sprite.
func icon(name string) template.HTML {
	return template.HTML(`<svg class="i" aria-hidden="true"><use href="/static/icons.svg#` +
		template.HTMLEscapeString(name) + `"/></svg>`)
}

// initial is the avatar letter for a user name.
func initial(name string) string {
	for _, r := range strings.TrimSpace(name) {
		return strings.ToUpper(string(r))
	}
	return "?"
}

// renderPage renders a full page. Output is buffered so a template error
// still yields a clean 500.
func (s *Server) renderPage(w http.ResponseWriter, r *http.Request, status int, page string, data any) {
	v := view{
		User:       auth.UserFrom(r.Context()),
		Path:       r.URL.Path,
		CurrentURL: r.URL.RequestURI(),
		Version:    s.version,
		Page:       data,
	}
	var buf bytes.Buffer
	if err := s.pages[page].ExecuteTemplate(&buf, "layout", v); err != nil {
		reqlog.From(r.Context()).Error("error rendering template", "page", page, "err", err)
		http.Error(w, "Internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

type messagePage struct {
	Title   string
	Message string
}

func (s *Server) renderMessage(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	s.renderPage(w, r, status, "message", messagePage{Title: title, Message: message})
}

func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	reqlog.From(r.Context()).Error("request failed", "err", err)
	s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Something went wrong.")
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	s.renderMessage(w, r, http.StatusNotFound, "Not found", "Page not found.")
}
