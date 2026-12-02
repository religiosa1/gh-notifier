// Package notify delivers item updates to the user.
package notify

import (
	"context"
	"errors"
	"fmt"
)

// Notification is an update about one issue or PR. Every notifier formats
// it for its own medium.
type Notification struct {
	Key       string // owner/repo#12
	Kind      string // PR or ISSUE
	ItemTitle string
	URL       string
	Lines     []string // plain text, one per event
}

type Notifier interface {
	Name() string
	Notify(ctx context.Context, n Notification) error
}

// Multi sends to every notifier, even if some of them fail.
type Multi []Notifier

func (m Multi) Name() string { return "multi" }

func (m Multi) Notify(ctx context.Context, n Notification) error {
	var errs []error
	for _, notifier := range m {
		if err := notifier.Notify(ctx, n); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", notifier.Name(), err))
		}
	}
	return errors.Join(errs...)
}
