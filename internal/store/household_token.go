package store

import (
	"context"
	"fmt"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxHouseholdTokens = 10
	// A script posts every few minutes: writing each use would be the busiest
	// write in the database, for a date nobody reads to the minute.
	tokenUseEvery = time.Hour
)

// HouseholdTokenRepo keeps what scripts prove their household with (SPEC §20).
type HouseholdTokenRepo struct {
	pool *pgxpool.Pool
}

func NewHouseholdTokenRepo(pool *pgxpool.Pool) *HouseholdTokenRepo {
	return &HouseholdTokenRepo{pool: pool}
}

func (r *HouseholdTokenRepo) List(ctx context.Context, hh domain.HouseholdID) ([]HouseholdToken, error) {
	var out []HouseholdToken
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, name, created_at, last_used_at FROM household_tokens
			WHERE household_id = $1 ORDER BY created_at, id`, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing household tokens: %w", err)
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (HouseholdToken, error) {
			var t HouseholdToken
			err := row.Scan(&t.ID, &t.Name, &t.CreatedAt, &t.LastUsedAt)
			return t, err
		})
		if err != nil {
			return fmt.Errorf("listing household tokens: %w", err)
		}
		return nil
	})
	return out, err
}

// Create is ErrTooMany when hh has as many tokens as it may.
func (r *HouseholdTokenRepo) Create(ctx context.Context, hh domain.HouseholdID, name string, tokenHash []byte) (HouseholdToken, error) {
	out := HouseholdToken{Name: name}
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		if err := lockHousehold(ctx, tx, hh); err != nil {
			return err
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM household_tokens WHERE household_id = $1`, uuid.UUID(hh)).Scan(&have); err != nil {
			return fmt.Errorf("creating household token: %w", err)
		}
		if have >= maxHouseholdTokens {
			return ErrTooMany
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO household_tokens (household_id, name, token_hash) VALUES ($1, $2, $3)
			RETURNING id, created_at`, uuid.UUID(hh), name, tokenHash).Scan(&out.ID, &out.CreatedAt); err != nil {
			return fmt.Errorf("creating household token: %w", err)
		}
		return nil
	})
	return out, err
}

func (r *HouseholdTokenRepo) Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM household_tokens WHERE id = $1 AND household_id = $2`, id, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("deleting household token: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Household finds whose token this is, or ErrNotFound, and records that it was
// used. It is on SPEC §17's shared list: the token is how the household is found.
func (r *HouseholdTokenRepo) Household(ctx context.Context, tokenHash []byte, now time.Time) (domain.HouseholdID, error) {
	var hh uuid.UUID
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var id uuid.UUID
		var used *time.Time
		if err := tx.QueryRow(ctx, `SELECT id, household_id, last_used_at FROM household_tokens WHERE token_hash = $1`,
			tokenHash).Scan(&id, &hh, &used); err != nil {
			return fmt.Errorf("finding household token: %w", mapNoRows(err))
		}
		if used != nil && now.Sub(*used) < tokenUseEvery {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE household_tokens SET last_used_at = $2 WHERE id = $1`, id, now); err != nil {
			return fmt.Errorf("recording use of a household token: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.HouseholdID{}, err
	}
	return domain.HouseholdID(hh), nil
}
