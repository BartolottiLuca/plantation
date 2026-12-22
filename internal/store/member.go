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

// maxOpenInvitations bounds how many strangers one household can have the app
// write to.
const maxOpenInvitations = 10

// MemberRepo is a household's people and whom it has invited.
type MemberRepo struct {
	pool *pgxpool.Pool
}

func NewMemberRepo(pool *pgxpool.Pool) *MemberRepo {
	return &MemberRepo{pool: pool}
}

func (r *MemberRepo) List(ctx context.Context, hh domain.HouseholdID) ([]Member, error) {
	var out []Member
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT u.id, u.email, u.created_at, m.created_at
			FROM memberships m JOIN users u ON u.id = m.user_id
			WHERE m.household_id = $1
			ORDER BY m.created_at, u.email`, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing members: %w", err)
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Member, error) {
			var (
				m  Member
				id uuid.UUID
			)
			err := row.Scan(&id, &m.User.Email, &m.User.CreatedAt, &m.JoinedAt)
			m.User.ID = domain.UserID(id)
			return m, err
		})
		if err != nil {
			return fmt.Errorf("listing members: %w", err)
		}
		return nil
	})
	return out, err
}

// Remove takes a member out of hh, or is ErrLastMember.
func (r *MemberRepo) Remove(ctx context.Context, hh domain.HouseholdID, user domain.UserID) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		// Without the lock, two members removing each other would both succeed.
		if err := lockHousehold(ctx, tx, hh); err != nil {
			return err
		}
		var members int
		var member bool
		if err := tx.QueryRow(ctx, `
			SELECT count(*), COALESCE(bool_or(user_id = $2), false)
			FROM memberships WHERE household_id = $1`, uuid.UUID(hh), uuid.UUID(user)).Scan(&members, &member); err != nil {
			return fmt.Errorf("removing member: %w", err)
		}
		if !member {
			return ErrNotFound
		}
		if members == 1 {
			return ErrLastMember
		}
		if _, err := tx.Exec(ctx, `DELETE FROM memberships WHERE household_id = $1 AND user_id = $2`,
			uuid.UUID(hh), uuid.UUID(user)); err != nil {
			return fmt.Errorf("removing member: %w", err)
		}
		return nil
	})
}

// Invite asks an address to join hh, or renews an invitation already made. It
// is ErrConflict for someone who is a member, and ErrTooMany when hh has as
// many open invitations as it may.
func (r *MemberRepo) Invite(ctx context.Context, hh domain.HouseholdID, by domain.UserID, email string, now, expires time.Time) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		if err := lockHousehold(ctx, tx, hh); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM invitations WHERE household_id = $1 AND expires_at <= $2`,
			uuid.UUID(hh), now); err != nil {
			return fmt.Errorf("inviting: %w", err)
		}
		var member bool
		var others int
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM memberships m JOIN users u ON u.id = m.user_id
					WHERE m.household_id = $1 AND u.email = $2),
				(SELECT count(*) FROM invitations WHERE household_id = $1 AND email <> $2)`,
			uuid.UUID(hh), email).Scan(&member, &others); err != nil {
			return fmt.Errorf("inviting: %w", err)
		}
		if member {
			return ErrConflict
		}
		if others >= maxOpenInvitations {
			return ErrTooMany
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO invitations (household_id, email, invited_by, expires_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (household_id, email) DO UPDATE
			SET invited_by = EXCLUDED.invited_by, expires_at = EXCLUDED.expires_at`,
			uuid.UUID(hh), email, uuid.UUID(by), expires); err != nil {
			return fmt.Errorf("inviting: %w", err)
		}
		return nil
	})
}

// Invitations lists hh's open invitations.
func (r *MemberRepo) Invitations(ctx context.Context, hh domain.HouseholdID, now time.Time) ([]Invitation, error) {
	var out []Invitation
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var err error
		out, err = listInvitations(ctx, tx, `WHERE i.household_id = $1 AND i.expires_at > $2`, uuid.UUID(hh), now)
		return err
	})
	return out, err
}

func (r *MemberRepo) Revoke(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM invitations WHERE id = $1 AND household_id = $2`, id, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("revoking invitation: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func lockHousehold(ctx context.Context, tx pgx.Tx, hh domain.HouseholdID) error {
	if _, err := tx.Exec(ctx, `SELECT 1 FROM households WHERE id = $1 FOR NO KEY UPDATE`, uuid.UUID(hh)); err != nil {
		return fmt.Errorf("locking household: %w", err)
	}
	return nil
}
