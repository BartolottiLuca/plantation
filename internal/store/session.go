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

// SessionRepo keeps signed-in browsers and unspent sign-in links. It is on SPEC
// §17's shared list: a session is how a request's household is found. It only
// ever sees the hash of a token.
type SessionRepo struct {
	pool *pgxpool.Pool
}

func NewSessionRepo(pool *pgxpool.Pool) *SessionRepo {
	return &SessionRepo{pool: pool}
}

// Create starts a session, and clears out whatever has expired: sign-ins are
// rare enough to carry the cleaning.
func (r *SessionRepo) Create(ctx context.Context, tokenHash []byte, user domain.UserID, now, expires time.Time) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1`, now); err != nil {
			return fmt.Errorf("clearing expired sessions: %w", err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sign_in_links WHERE expires_at <= $1`, now); err != nil {
			return fmt.Errorf("clearing expired sign-in links: %w", err)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO sessions (token_hash, user_id, created_at, last_seen_at, expires_at)
			VALUES ($1, $2, $3, $3, $4)`, tokenHash, uuid.UUID(user), now, expires); err != nil {
			return fmt.Errorf("creating session: %w", err)
		}
		return nil
	})
}

// Find returns a live session, or ErrNotFound.
func (r *SessionRepo) Find(ctx context.Context, tokenHash []byte, now time.Time) (Session, error) {
	var out Session
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var user uuid.UUID
		var hh *uuid.UUID
		err := tx.QueryRow(ctx, `
			SELECT u.id, u.email, u.created_at, `+householdInUse+`, s.last_seen_at
			FROM sessions s JOIN users u ON u.id = s.user_id
			WHERE s.token_hash = $1 AND s.expires_at > $2`, tokenHash, now).
			Scan(&user, &out.User.Email, &out.User.CreatedAt, &hh, &out.LastSeenAt)
		if err != nil {
			return fmt.Errorf("finding session: %w", mapNoRows(err))
		}
		out.User.ID = domain.UserID(user)
		out.HouseholdID = (*domain.HouseholdID)(hh)
		return nil
	})
	if err != nil {
		return Session{}, err
	}
	return out, nil
}

// Touch records a use at now and moves the expiry to idle after it, but never
// past longest after the session began.
func (r *SessionRepo) Touch(ctx context.Context, tokenHash []byte, now time.Time, idle, longest time.Duration) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			UPDATE sessions
			SET last_seen_at = $2, expires_at = LEAST($3::timestamptz, created_at + $4::interval)
			WHERE token_hash = $1`, tokenHash, now, now.Add(idle), longest); err != nil {
			return fmt.Errorf("touching session: %w", err)
		}
		return nil
	})
}

// Delete succeeds when the session is already gone.
func (r *SessionRepo) Delete(ctx context.Context, tokenHash []byte) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash); err != nil {
			return fmt.Errorf("deleting session: %w", err)
		}
		return nil
	})
}

func (r *SessionRepo) DeleteAll(ctx context.Context, user domain.UserID) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, uuid.UUID(user)); err != nil {
			return fmt.Errorf("deleting a user's sessions: %w", err)
		}
		return nil
	})
}

func (r *SessionRepo) CreateLink(ctx context.Context, tokenHash []byte, email string, expires time.Time) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO sign_in_links (token_hash, email, expires_at) VALUES ($1, $2, $3)`,
			tokenHash, email, expires); err != nil {
			return fmt.Errorf("creating sign-in link: %w", err)
		}
		return nil
	})
}

// LinkEmail returns whom an unspent link signs in, and leaves it unspent.
func (r *SessionRepo) LinkEmail(ctx context.Context, tokenHash []byte, now time.Time) (string, error) {
	return r.link(ctx, `SELECT email FROM sign_in_links WHERE token_hash = $1 AND expires_at > $2`, tokenHash, now)
}

// RedeemLink spends a link: whoever deletes the row has it.
func (r *SessionRepo) RedeemLink(ctx context.Context, tokenHash []byte, now time.Time) (string, error) {
	return r.link(ctx, `DELETE FROM sign_in_links WHERE token_hash = $1 AND expires_at > $2 RETURNING email`, tokenHash, now)
}

func (r *SessionRepo) link(ctx context.Context, query string, tokenHash []byte, now time.Time) (string, error) {
	var email string
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, query, tokenHash, now).Scan(&email); err != nil {
			return fmt.Errorf("reading sign-in link: %w", mapNoRows(err))
		}
		return nil
	})
	return email, err
}
