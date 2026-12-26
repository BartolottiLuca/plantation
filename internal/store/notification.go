package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type NotificationRepo struct {
	pool *pgxpool.Pool
}

func NewNotificationRepo(pool *pgxpool.Pool) *NotificationRepo {
	return &NotificationRepo{pool: pool}
}

func (r *NotificationRepo) Claim(ctx context.Context, hh domain.HouseholdID, dedupeKey, kind string) (bool, error) {
	var claimed bool
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `
			INSERT INTO notifications (household_id, dedupe_key, kind, status)
			VALUES ($1, $2, $3, 'claimed')
			ON CONFLICT (household_id, dedupe_key) DO NOTHING
			RETURNING id`, uuid.UUID(hh), dedupeKey, kind).Scan(&id)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				claimed = false
				return nil
			}
			return fmt.Errorf("claiming notification: %w", err)
		}
		claimed = true
		return nil
	})
	return claimed, err
}

func (r *NotificationRepo) MarkSent(ctx context.Context, hh domain.HouseholdID, dedupeKey string) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE notifications SET status = 'sent', sent_at = now()
			WHERE household_id = $1 AND dedupe_key = $2`, uuid.UUID(hh), dedupeKey)
		if err != nil {
			return fmt.Errorf("marking notification sent: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (r *NotificationRepo) MarkFailed(ctx context.Context, hh domain.HouseholdID, dedupeKey, lastError string) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE notifications
			SET status = 'failed', last_error = $3, attempts = attempts + 1
			WHERE household_id = $1 AND dedupe_key = $2`, uuid.UUID(hh), dedupeKey, lastError)
		if err != nil {
			return fmt.Errorf("marking notification failed: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (r *NotificationRepo) RecordSkipped(ctx context.Context, hh domain.HouseholdID, dedupeKey, kind string) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO notifications (household_id, dedupe_key, kind, status)
			VALUES ($1, $2, $3, 'skipped')
			ON CONFLICT (household_id, dedupe_key) DO NOTHING`, uuid.UUID(hh), dedupeKey, kind)
		if err != nil {
			return fmt.Errorf("recording skipped notification: %w", err)
		}
		return nil
	})
}

// StaleClaims is deployment-wide (SPEC §17); each row carries its household so
// the sweep settles it for its owner.
func (r *NotificationRepo) StaleClaims(ctx context.Context, olderThan time.Time) ([]Notification, error) {
	var out []Notification
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, household_id, dedupe_key, kind, status, claimed_at, sent_at, attempts, body, last_error
			FROM notifications
			WHERE status = 'claimed' AND claimed_at < $1
			ORDER BY claimed_at ASC`, olderThan)
		if err != nil {
			return fmt.Errorf("listing stale claims: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			n, err := scanNotification(rows)
			if err != nil {
				return fmt.Errorf("listing stale claims: %w", err)
			}
			out = append(out, n)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing stale claims: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []Notification{}
	}
	return out, nil
}

func scanNotification(row speciesScanner) (Notification, error) {
	var (
		n  Notification
		hh uuid.UUID
	)
	err := row.Scan(
		&n.ID, &hh, &n.DedupeKey, &n.Kind, &n.Status, &n.ClaimedAt, &n.SentAt,
		&n.Attempts, &n.Body, &n.LastError,
	)
	n.HouseholdID = domain.HouseholdID(hh)
	return n, err
}
