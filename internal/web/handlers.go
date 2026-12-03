package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/religiosa1/gh-notifier/internal/auth"
	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/reqlog"
	"github.com/religiosa1/gh-notifier/internal/store"
)

type listPage struct {
	Filter store.Filter
	Items  []store.Item
	// Recent GitHub requests, and how many of them failed; watched page only.
	CallsTotal  int
	CallsFailed int
	// Watch form state, set when watching failed.
	WatchRef   string
	WatchError string
}

func (p listPage) HasFilters() bool {
	return strings.TrimSpace(p.Filter.Query) != "" || p.Filter.Kind != ""
}

func (s *Server) watched(w http.ResponseWriter, r *http.Request) {
	s.renderList(w, r, http.StatusOK, listPage{Filter: filterFrom(r, false)})
}

func (s *Server) archived(w http.ResponseWriter, r *http.Request) {
	s.renderList(w, r, http.StatusOK, listPage{Filter: filterFrom(r, true)})
}

func filterFrom(r *http.Request, archived bool) store.Filter {
	query := r.URL.Query()
	f := store.Filter{Query: query.Get("q"), Archived: archived}
	if kind := store.Kind(query.Get("type")); kind == store.KindIssue || kind == store.KindPR {
		f.Kind = kind
	}
	return f
}

// renderList fills in the page's items from its filter.
func (s *Server) renderList(w http.ResponseWriter, r *http.Request, status int, page listPage) {
	var err error
	if page.Items, err = s.db.ListItems(page.Filter); err != nil {
		s.serverError(w, r, err)
		return
	}
	if !page.Filter.Archived {
		if page.CallsTotal, page.CallsFailed, err = s.db.GitHubCallStats(); err != nil {
			s.serverError(w, r, err)
			return
		}
	}
	s.renderPage(w, r, status, "list", page)
}

func (s *Server) watch(w http.ResponseWriter, r *http.Request) {
	ref := strings.TrimSpace(r.PostFormValue("ref"))
	_, err := s.watcher.Watch(r.Context(), ref)
	if err == nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	page := listPage{WatchRef: ref, WatchError: err.Error()}
	status := http.StatusUnprocessableEntity
	switch {
	case errors.Is(err, github.ErrInvalidRef):
	case errors.Is(err, github.ErrNotFound):
		page.WatchError = "Not found, or the GitHub token can't access it."
	default:
		reqlog.From(r.Context()).Error("watching failed", "ref", ref, "err", err)
		page.WatchError = "GitHub request failed, try again later."
		status = http.StatusBadGateway
	}
	s.renderList(w, r, status, page)
}

// loadItem loads the {id} item, rendering 404 if there's none.
func (s *Server) loadItem(w http.ResponseWriter, r *http.Request) (store.Item, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.notFound(w, r)
		return store.Item{}, false
	}
	item, err := s.db.GetItem(id)
	if errors.Is(err, store.ErrNotFound) {
		s.notFound(w, r)
		return item, false
	}
	if err != nil {
		s.serverError(w, r, err)
		return item, false
	}
	return item, true
}

func (s *Server) showItem(w http.ResponseWriter, r *http.Request) {
	if item, ok := s.loadItem(w, r); ok {
		s.renderPage(w, r, http.StatusOK, "item", item)
	}
}

func (s *Server) unwatch(w http.ResponseWriter, r *http.Request) {
	s.changeItem(w, r, func(id int64) error { return s.db.Archive(id, store.ReasonManual) })
}

func (s *Server) restore(w http.ResponseWriter, r *http.Request) {
	s.changeItem(w, r, s.db.Restore)
}

// changeItem applies change to the {id} item, then goes back to the page the
// form was on.
func (s *Server) changeItem(w http.ResponseWriter, r *http.Request, change func(id int64) error) {
	item, ok := s.loadItem(w, r)
	if !ok {
		return
	}
	if err := change(item.ID); err != nil {
		s.serverError(w, r, err)
		return
	}
	http.Redirect(w, r, auth.SafeRedirect(r.PostFormValue("next")), http.StatusSeeOther)
}

// maxPollMinutes is a week: anything longer is effectively "off".
const maxPollMinutes = 7 * 24 * 60

type settingsPage struct {
	PollIntervalMinutes string // as entered, so an invalid value can be fixed
	PollIntervalError   string
	Saved               bool
	Notifiers           []string
	TestSent            bool
	TestError           string
}

const callsPageSize = 20

type pollsPage struct {
	Calls         []store.GitHubCall
	Total, Failed int
	// Pagination links; 0 if there's no such page.
	NewerPage, OlderPage int
}

func (s *Server) polls(w http.ResponseWriter, r *http.Request) {
	pageNumber, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageNumber = max(pageNumber, 1)
	calls, more, err := s.db.GitHubCalls(pageNumber, callsPageSize)
	if err != nil {
		s.serverError(w, r, err)
		return
	}
	page := pollsPage{Calls: calls, NewerPage: pageNumber - 1}
	if more {
		page.OlderPage = pageNumber + 1
	}
	if page.Total, page.Failed, err = s.db.GitHubCallStats(); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.renderPage(w, r, http.StatusOK, "polls", page)
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	s.renderSettings(w, r, http.StatusOK, settingsPage{Saved: r.URL.Query().Has("saved")})
}

// renderSettings fills in the stored interval, unless the page carries one
// as entered.
func (s *Server) renderSettings(w http.ResponseWriter, r *http.Request, status int, page settingsPage) {
	if page.PollIntervalMinutes == "" {
		settings, err := s.db.Settings()
		if err != nil {
			s.serverError(w, r, err)
			return
		}
		page.PollIntervalMinutes = strconv.Itoa(settings.PollIntervalMinutes)
	}
	page.Notifiers = s.watcher.NotifierNames()
	s.renderPage(w, r, status, "settings", page)
}

func (s *Server) saveSettings(w http.ResponseWriter, r *http.Request) {
	value := strings.TrimSpace(r.PostFormValue("poll_interval_minutes"))
	minutes, err := strconv.Atoi(value)
	if err != nil || minutes < 1 || minutes > maxPollMinutes {
		s.renderSettings(w, r, http.StatusUnprocessableEntity, settingsPage{
			PollIntervalMinutes: value,
			PollIntervalError:   fmt.Sprintf("Enter a whole number of minutes, from 1 to %d.", maxPollMinutes),
		})
		return
	}
	if err := s.db.SetPollInterval(minutes); err != nil {
		s.serverError(w, r, err)
		return
	}
	s.watcher.Reschedule()
	reqlog.From(r.Context()).Info("poll interval changed", "minutes", minutes)
	http.Redirect(w, r, "/settings?saved", http.StatusSeeOther)
}

func (s *Server) testNotification(w http.ResponseWriter, r *http.Request) {
	page := settingsPage{TestSent: true}
	status := http.StatusOK
	if err := s.watcher.TestNotification(r.Context()); err != nil {
		reqlog.From(r.Context()).Error("test notification failed", "err", err)
		page.TestError = err.Error()
		status = http.StatusBadGateway
	}
	s.renderSettings(w, r, status, page)
}
