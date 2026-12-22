package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// NotificationTargetRepo holds each household's Discord webhook URL, a secret
// that no log line or error may carry. It stores what it is given:
// notify.ParseWebhook decides what is acceptable.
type NotificationTargetRepo struct {
	pool *pgxpool.Pool
}

func NewNotificationTargetRepo(pool *pgxpool.Pool) *NotificationTargetRepo {
	return &NotificationTargetRepo{pool: pool}
}

// Webhook returns "" for a household that has none.
func (r *NotificationTargetRepo) Webhook(ctx context.Context, hh domain.HouseholdID) (string, error) {
	var out string
	err := Retry(ctx, func(ctx context.Context) error {
		err := r.pool.QueryRow(ctx, `SELECT discord_webhook_url FROM notification_targets WHERE household_id = $1`,
			uuid.UUID(hh)).Scan(&out)
		if errors.Is(err, pgx.ErrNoRows) {
			out = ""
			return nil
		}
		if err != nil {
			return fmt.Errorf("reading notification target: %w", err)
		}
		return nil
	})
	return out, err
}

func (r *NotificationTargetRepo) HasWebhook(ctx context.Context, hh domain.HouseholdID) (bool, error) {
	var ok bool
	err := Retry(ctx, func(ctx context.Context) error {
		if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM notification_targets WHERE household_id = $1)`,
			uuid.UUID(hh)).Scan(&ok); err != nil {
			return fmt.Errorf("checking notification target: %w", err)
		}
		return nil
	})
	return ok, err
}

func (r *NotificationTargetRepo) SetWebhook(ctx context.Context, hh domain.HouseholdID, url string) error {
	return Retry(ctx, func(ctx context.Context) error {
		return setWebhook(ctx, r.pool, hh, url)
	})
}

// ClearWebhook succeeds when there is nothing to clear.
func (r *NotificationTargetRepo) ClearWebhook(ctx context.Context, hh domain.HouseholdID) error {
	return Retry(ctx, func(ctx context.Context) error {
		if _, err := r.pool.Exec(ctx, `DELETE FROM notification_targets WHERE household_id = $1`, uuid.UUID(hh)); err != nil {
			return fmt.Errorf("clearing notification target: %w", err)
		}
		return nil
	})
}

type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func setWebhook(ctx context.Context, db execer, hh domain.HouseholdID, url string) error {
	if _, err := db.Exec(ctx, `
		INSERT INTO notification_targets (household_id, discord_webhook_url) VALUES ($1, $2)
		ON CONFLICT (household_id) DO UPDATE
		SET discord_webhook_url = EXCLUDED.discord_webhook_url, updated_at = now()`,
		uuid.UUID(hh), url); err != nil {
		return fmt.Errorf("saving notification target: %w", err)
	}
	return nil
}
