// Package watcher polls watched items and sends notifications about them.
package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/religiosa1/gh-notifier/internal/github"
	"github.com/religiosa1/gh-notifier/internal/notify"
	"github.com/religiosa1/gh-notifier/internal/reqlog"
	"github.com/religiosa1/gh-notifier/internal/store"
)

type Watcher struct {
	db       *store.DB
	gh       *github.Client
	notifier notify.Multi
	wake     chan struct{}
}

// New also makes gh record its requests in db, for the polls page.
func New(db *store.DB, gh *github.Client, notifier notify.Multi) *Watcher {
	gh.Record = func(ctx context.Context, call github.Call) {
		stored := store.GitHubCall{
			At:            call.At,
			Op:            call.Op,
			Items:         strings.Join(call.Items, " "),
			Status:        call.Status,
			DurationMS:    call.Duration.Milliseconds(),
			GraphQLErrors: strings.Join(call.GraphQLErrors, "\n"),
		}
		if call.Err != nil {
			stored.Error = call.Err.Error()
		}
		if err := db.AddGitHubCall(stored); err != nil {
			reqlog.From(ctx).Error("error recording a GitHub request", "err", err)
		}
	}
	return &Watcher{db: db, gh: gh, notifier: notifier, wake: make(chan struct{}, 1)}
}

// Run polls right away, then every poll interval until ctx is done. The
// interval is counted from the end of a poll, so slow polls never overlap.
func (w *Watcher) Run(ctx context.Context) {
	for {
		if err := w.PollAll(ctx); err != nil && ctx.Err() == nil {
			slog.Error("poll failed", "err", err)
		}
		if !w.sleep(ctx, time.Now()) {
			return
		}
	}
}

// sleep waits for the poll interval since lastPoll, re-reading it when it's
// changed. Returns false once ctx is done.
func (w *Watcher) sleep(ctx context.Context, lastPoll time.Time) bool {
	for {
		interval := time.Minute
		if settings, err := w.db.Settings(); err != nil {
			slog.Error("error reading the poll interval, using 1m", "err", err)
		} else {
			interval = settings.PollInterval()
		}
		timer := time.NewTimer(time.Until(lastPoll.Add(interval)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
			return true
		case <-w.wake:
			timer.Stop()
		}
	}
}

// Reschedule makes a sleeping Run pick up a changed poll interval.
func (w *Watcher) Reschedule() {
	select {
	case w.wake <- struct{}{}:
	default: // a wake-up is already pending
	}
}

// NotifierNames lists the configured notifiers.
func (w *Watcher) NotifierNames() []string {
	names := make([]string, len(w.notifier))
	for i, n := range w.notifier {
		names[i] = n.Name()
	}
	return names
}

// PollAll polls every watched item. A failed batch doesn't stop the others.
func (w *Watcher) PollAll(ctx context.Context) error {
	items, err := w.db.WatchedItems()
	if err != nil {
		return err
	}
	var errs []error
	for start := 0; start < len(items); start += github.BatchSize {
		batch := items[start:min(start+github.BatchSize, len(items))]
		if err := w.pollBatch(ctx, batch); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (w *Watcher) pollBatch(ctx context.Context, items []store.Item) error {
	pollItems := make([]github.PollItem, len(items))
	for i, item := range items {
		pollItems[i] = github.PollItem{NodeID: item.NodeID, Key: item.Key(), Since: item.LastChecked}
	}
	// Taken before the request: overlap may re-report an event, but never drops one.
	checkedAt := time.Now()
	viewer, results, err := w.gh.Poll(ctx, pollItems)
	if err != nil {
		return err
	}

	var errs []error
	for i, item := range items {
		logger := slog.With("item", item.Key())
		node := results[i].Node
		if node == nil {
			if results[i].Gone {
				logger.Warn("no longer exists, archiving")
				if err := w.db.Archive(item.ID, store.ReasonGone); err != nil {
					errs = append(errs, err)
				}
			} else {
				logger.Warn("no data this round, will retry")
			}
			continue
		}

		if lines := github.Summarize(node, viewer, item.Commits); len(lines) > 0 {
			if err := w.notifier.Notify(ctx, notification(node, lines)); err != nil {
				// last_checked isn't advanced, so this gets retried next time.
				errs = append(errs, fmt.Errorf("%s: notify: %w", item.Key(), err))
				continue
			}
			logger.Info("notified", "updates", len(lines))
		}

		if err := w.db.UpdateChecked(item.ID, snapshot(node), checkedAt); err != nil {
			errs = append(errs, err)
			continue
		}
		// Archived only on the transition: a restored closed item stays
		// watched, e.g. for comments or a reopen.
		if !github.IsTerminal(item.State) && node.IsTerminal() {
			reason := store.ReasonClosed
			if node.State == "MERGED" {
				reason = store.ReasonMerged
			}
			logger.Info("archiving", "reason", reason)
			if err := w.db.Archive(item.ID, reason); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Watch starts watching an issue/PR given as a URL or owner/repo#123,
// restoring it if it's archived.
func (w *Watcher) Watch(ctx context.Context, ref string) (store.Item, error) {
	owner, repo, number, err := github.ParseRef(ref)
	if err != nil {
		return store.Item{}, err
	}
	checkedAt := time.Now()
	node, err := w.gh.Fetch(ctx, owner, repo, number)
	if err != nil {
		return store.Item{}, err
	}
	return w.db.Watch(snapshot(node), checkedAt)
}

// TestNotification sends a notification to check the notifiers' setup.
func (w *Watcher) TestNotification(ctx context.Context) error {
	return w.notifier.Notify(ctx, notify.Notification{
		Key:   "gh-notifier test",
		Lines: []string{"Test notification from gh-notifier."},
	})
}

func snapshot(n *github.Node) store.Snapshot {
	kind := store.KindIssue
	if n.IsPR() {
		kind = store.KindPR
	}
	return store.Snapshot{
		NodeID:  n.ID,
		Owner:   n.Repository.Owner.Login,
		Repo:    n.Repository.Name,
		Number:  n.Number,
		Kind:    kind,
		Title:   n.Title,
		URL:     n.URL,
		State:   n.State,
		Commits: n.CommitCount(),
	}
}

func notification(n *github.Node, lines []string) notify.Notification {
	kind := "ISSUE"
	if n.IsPR() {
		kind = "PR"
	}
	return notify.Notification{
		Key:       fmt.Sprintf("%s/%s#%d", n.Repository.Owner.Login, n.Repository.Name, n.Number),
		Kind:      kind,
		ItemTitle: n.Title,
		URL:       n.URL,
		Lines:     lines,
	}
}
