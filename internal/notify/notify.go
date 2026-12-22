// Package notify delivers Discord messages through an idempotent outbox.
package notify

import (
	"context"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

type Message struct {
	Title       string
	Description string
	URL         string
}

type Notifier interface {
	// SendOnce is idempotent on (hh, dedupeKey): a key that household already
	// claimed is a no-op. So is a household with no notification target, and that
	// records nothing (SPEC §8).
	SendOnce(ctx context.Context, hh domain.HouseholdID, dedupeKey, kind string, msg Message) error
}

type NoopNotifier struct{}

func (*NoopNotifier) SendOnce(context.Context, domain.HouseholdID, string, string, Message) error {
	return nil
}

var _ Notifier = (*NoopNotifier)(nil)
