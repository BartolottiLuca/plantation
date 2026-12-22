package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type TadoTokenRepo struct {
	pool *pgxpool.Pool
}

func NewTadoTokenRepo(pool *pgxpool.Pool) *TadoTokenRepo {
	return &TadoTokenRepo{pool: pool}
}

// No row is the normal state of a household never linked (SPEC §5), not an error.
func (r *TadoTokenRepo) Load(ctx context.Context, hh domain.HouseholdID) (TadoToken, error) {
	var tok TadoToken
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		got, err := scanTadoToken(tx.QueryRow(ctx, tadoTokenSelect+` WHERE household_id = $1`, uuid.UUID(hh)))
		if errors.Is(err, pgx.ErrNoRows) {
			tok = TadoToken{State: TadoUnlinked}
			return nil
		}
		if err != nil {
			return fmt.Errorf("loading tado token: %w", err)
		}
		tok = got
		return nil
	})
	return tok, err
}

// WithLock begins a transaction, locks the household's tado_token row
// (creating it unlinked if missing), and hands fn the current values plus a
// writer bound to that transaction and household. A rotated refresh token must
// be persisted through the writer before the access token is used. There is no
// unlocked Save — two callers (scheduler and HTTP) would otherwise spend the
// same rotating refresh token.
func (r *TadoTokenRepo) WithLock(ctx context.Context, hh domain.HouseholdID, fn func(ctx context.Context, current TadoToken, w TadoTokenWriter) error) error {
	tx, err := r.pool.BeginTx(ctx, householdTx(hh))
	if err != nil {
		return fmt.Errorf("locking tado token: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `
		INSERT INTO tado_token (household_id) VALUES ($1)
		ON CONFLICT (household_id) DO NOTHING`, uuid.UUID(hh)); err != nil {
		return fmt.Errorf("creating tado token row: %w", err)
	}
	current, err := scanTadoToken(tx.QueryRow(ctx, tadoTokenSelect+` WHERE household_id = $1 FOR UPDATE`, uuid.UUID(hh)))
	if err != nil {
		return fmt.Errorf("locking tado token: %w", mapNoRows(err))
	}
	if err := fn(ctx, current, tadoTokenWriter{tx: tx, hh: hh}); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing tado token: %w", err)
	}
	return nil
}

const tadoTokenSelect = `
	SELECT access_token, access_expires_at, refresh_token, previous_refresh_token,
		refresh_obtained_at, home_id, state, updated_at
	FROM tado_token`

type tadoTokenWriter struct {
	tx pgx.Tx
	hh domain.HouseholdID
}

func (w tadoTokenWriter) Write(ctx context.Context, tok TadoToken) error {
	_, err := w.tx.Exec(ctx, `
		UPDATE tado_token SET
			access_token = $2,
			access_expires_at = $3,
			refresh_token = $4,
			previous_refresh_token = $5,
			refresh_obtained_at = $6,
			home_id = $7,
			state = $8,
			updated_at = now()
		WHERE household_id = $1`,
		uuid.UUID(w.hh),
		tok.AccessToken, tok.AccessExpiresAt, tok.RefreshToken, tok.PreviousRefreshToken,
		tok.RefreshObtainedAt, tok.HomeID, tok.State,
	)
	if err != nil {
		return fmt.Errorf("writing tado token: %w", err)
	}
	return nil
}

func scanTadoToken(row speciesScanner) (TadoToken, error) {
	var tok TadoToken
	err := row.Scan(
		&tok.AccessToken, &tok.AccessExpiresAt, &tok.RefreshToken, &tok.PreviousRefreshToken,
		&tok.RefreshObtainedAt, &tok.HomeID, &tok.State, &tok.UpdatedAt,
	)
	return tok, err
}
