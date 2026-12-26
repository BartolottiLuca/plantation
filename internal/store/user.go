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

// UserRepo answers for a person, before or beside any one household, so it is on
// SPEC §17's shared list. Addresses arrive already normalised
// (identity.ParseEmail), and no error it returns quotes one.
type UserRepo struct {
	pool *pgxpool.Pool
}

func NewUserRepo(pool *pgxpool.Pool) *UserRepo {
	return &UserRepo{pool: pool}
}

// Ensure returns the account for an address, creating it the first time.
func (r *UserRepo) Ensure(ctx context.Context, email string) (domain.User, error) {
	var out domain.User
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var err error
		out, err = ensureUser(ctx, tx, email)
		return err
	})
	return out, err
}

func ensureUser(ctx context.Context, tx pgx.Tx, email string) (domain.User, error) {
	// The no-op update makes RETURNING answer for a row that already exists.
	u, err := scanUser(tx.QueryRow(ctx, `
		INSERT INTO users (email) VALUES ($1)
		ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
		RETURNING id, email, created_at`, email))
	if err != nil {
		return domain.User{}, fmt.Errorf("ensuring user: %w", err)
	}
	return u, nil
}

// EnsureMember gives an address an account and a place in hh. Repeating it
// changes nothing.
func (r *UserRepo) EnsureMember(ctx context.Context, email string, hh domain.HouseholdID) (domain.User, error) {
	var out domain.User
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		u, err := ensureUser(ctx, tx, email)
		if err != nil {
			return err
		}
		out = u
		return addMember(ctx, tx, u.ID, hh)
	})
	return out, err
}

func addMember(ctx context.Context, tx pgx.Tx, user domain.UserID, hh domain.HouseholdID) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO memberships (user_id, household_id) VALUES ($1, $2)
		ON CONFLICT DO NOTHING`, uuid.UUID(user), uuid.UUID(hh)); err != nil {
		return fmt.Errorf("adding member: %w", err)
	}
	return nil
}

// MaySignIn reports whether an address has an account or an open invitation.
func (r *UserRepo) MaySignIn(ctx context.Context, email string, now time.Time) (bool, error) {
	var ok bool
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `
			SELECT EXISTS (SELECT 1 FROM users WHERE email = $1)
				OR EXISTS (SELECT 1 FROM invitations WHERE email = $1 AND expires_at > $2)`, email, now).Scan(&ok); err != nil {
			return fmt.Errorf("checking who may sign in: %w", err)
		}
		return nil
	})
	return ok, err
}

// householdInUse is the household a users row "u" works in: the one chosen, or
// else the one joined first.
const householdInUse = `COALESCE(u.household_id, (
	SELECT m.household_id FROM memberships m WHERE m.user_id = u.id
	ORDER BY m.created_at, m.household_id LIMIT 1))`

// Households lists a user's households, the one joined first first.
func (r *UserRepo) Households(ctx context.Context, user domain.UserID) ([]Membership, error) {
	var out []Membership
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT h.id, h.name, h.id = `+householdInUse+`
			FROM users u
			JOIN memberships mine ON mine.user_id = u.id
			JOIN households h ON h.id = mine.household_id
			WHERE u.id = $1
			ORDER BY mine.created_at, h.id`, uuid.UUID(user))
		if err != nil {
			return fmt.Errorf("listing a user's households: %w", err)
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (Membership, error) {
			var (
				m  Membership
				id uuid.UUID
			)
			err := row.Scan(&id, &m.Name, &m.InUse)
			m.HouseholdID = domain.HouseholdID(id)
			return m, err
		})
		if err != nil {
			return fmt.Errorf("listing a user's households: %w", err)
		}
		return nil
	})
	return out, err
}

// UseHousehold makes hh the household the user works in. It is ErrNotFound
// unless they belong to it.
func (r *UserRepo) UseHousehold(ctx context.Context, user domain.UserID, hh domain.HouseholdID) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		return useHousehold(ctx, tx, user, hh)
	})
}

func useHousehold(ctx context.Context, tx pgx.Tx, user domain.UserID, hh domain.HouseholdID) error {
	tag, err := tx.Exec(ctx, `
		UPDATE users u SET household_id = m.household_id
		FROM memberships m
		WHERE u.id = $1 AND m.user_id = u.id AND m.household_id = $2`, uuid.UUID(user), uuid.UUID(hh))
	if err != nil {
		return fmt.Errorf("choosing a household: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// StartHousehold creates a household with its settings and one member. It is
// ErrConflict for a user who already belongs to one.
func (r *UserRepo) StartHousehold(ctx context.Context, user domain.UserID, name string, settings domain.HouseholdSettings) (domain.HouseholdID, error) {
	var out domain.HouseholdID
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		// The lock makes a double-clicked form create one household, not two.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM users WHERE id = $1 FOR UPDATE`, uuid.UUID(user)); err != nil {
			return err
		}
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM memberships WHERE user_id = $1)`, uuid.UUID(user)).Scan(&member); err != nil {
			return err
		}
		if member {
			return ErrConflict
		}
		hh, err := insertHousehold(ctx, tx, name, settings)
		if err != nil {
			return err
		}
		out = hh
		if err := addMember(ctx, tx, user, hh); err != nil {
			return err
		}
		return useHousehold(ctx, tx, user, hh)
	})
	if err != nil {
		return domain.HouseholdID{}, fmt.Errorf("starting a household: %w", err)
	}
	return out, nil
}

// Invitations lists the open invitations to the user's own address.
func (r *UserRepo) Invitations(ctx context.Context, user domain.UserID, now time.Time) ([]Invitation, error) {
	var out []Invitation
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var err error
		out, err = listInvitations(ctx, tx, `
			JOIN users u ON u.email = i.email
			WHERE u.id = $1 AND i.expires_at > $2`, uuid.UUID(user), now)
		return err
	})
	return out, err
}

// AcceptInvitation spends an invitation to the user's address, makes them a
// member, and makes that household the one they work in.
func (r *UserRepo) AcceptInvitation(ctx context.Context, user domain.UserID, id uuid.UUID, now time.Time) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var hh uuid.UUID
		err := tx.QueryRow(ctx, `
			DELETE FROM invitations i USING users u
			WHERE i.id = $1 AND u.id = $2 AND i.email = u.email AND i.expires_at > $3
			RETURNING i.household_id`, id, uuid.UUID(user), now).Scan(&hh)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("accepting an invitation: %w", err)
		}
		if err := addMember(ctx, tx, user, domain.HouseholdID(hh)); err != nil {
			return err
		}
		return useHousehold(ctx, tx, user, domain.HouseholdID(hh))
	})
}

func (r *UserRepo) DeclineInvitation(ctx context.Context, user domain.UserID, id uuid.UUID) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			DELETE FROM invitations i USING users u
			WHERE i.id = $1 AND u.id = $2 AND i.email = u.email`, id, uuid.UUID(user))
		if err != nil {
			return fmt.Errorf("declining an invitation: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func listInvitations(ctx context.Context, tx pgx.Tx, which string, args ...any) ([]Invitation, error) {
	rows, err := tx.Query(ctx, `
		SELECT i.id, i.email, h.name, b.email, i.expires_at
		FROM invitations i
		JOIN households h ON h.id = i.household_id
		JOIN users b ON b.id = i.invited_by
		`+which+`
		ORDER BY i.created_at, i.id`, args...)
	if err != nil {
		return nil, fmt.Errorf("listing invitations: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Invitation, error) {
		var i Invitation
		err := row.Scan(&i.ID, &i.Email, &i.HouseholdName, &i.InvitedBy, &i.ExpiresAt)
		return i, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing invitations: %w", err)
	}
	return out, nil
}

func scanUser(row speciesScanner) (domain.User, error) {
	var (
		u  domain.User
		id uuid.UUID
	)
	err := row.Scan(&id, &u.Email, &u.CreatedAt)
	u.ID = domain.UserID(id)
	return u, err
}
