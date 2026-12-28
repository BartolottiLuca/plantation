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

var (
	ErrAllowanceSpent = errors.New("the household has no drafts left")
	ErrBudgetSpent    = errors.New("the drafting budget is spent")
)

// draftGivenUp is when a draft that never ended stops using up an allowance: the
// app stopped while it ran. It is longer than any draft takes.
const draftGivenUp = 10 * time.Minute

// DraftRepo is what drafting has cost, and whose allowance it used (SPEC §16).
// Money is in millionths of a dollar.
type DraftRepo struct {
	pool *pgxpool.Pool
}

func NewDraftRepo(pool *pgxpool.Pool) *DraftRepo {
	return &DraftRepo{pool: pool}
}

// NewDraft is a draft about to start, and what it must stay within.
type NewDraft struct {
	Now    time.Time
	Model  string
	Most   int64 // the most it can cost
	Budget int64 // what every household's drafts together may cost this month
	// Counted is whether it uses up an allowance: Limit drafts since Since.
	Counted bool
	Limit   int
	Since   time.Time
}

type DraftEnd struct {
	Drafted                   bool // false gives the draft back to the household
	InputTokens, OutputTokens int64
	Cost                      int64
}

// Start reserves the most the draft can cost. It is ErrAllowanceSpent or
// ErrBudgetSpent when there is no room for it.
func (r *DraftRepo) Start(ctx context.Context, hh domain.HouseholdID, d NewDraft) (uuid.UUID, error) {
	var id uuid.UUID
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		// Two drafts that start at once must not both fit into the last of the budget.
		if _, err := tx.Exec(ctx, `LOCK TABLE species_drafts IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("starting draft: %w", err)
		}
		if d.Counted {
			used, err := countDrafts(ctx, tx, hh, d.Since, d.Now)
			if err != nil {
				return err
			}
			if used >= d.Limit {
				return ErrAllowanceSpent
			}
		}
		spent, err := spentOnDrafts(ctx, tx, d.Now)
		if err != nil {
			return err
		}
		if spent+d.Most > d.Budget {
			return ErrBudgetSpent
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO species_drafts (household_id, started_at, counted, model, cost_micros)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			uuid.UUID(hh), d.Now, d.Counted, d.Model, d.Most).Scan(&id); err != nil {
			return fmt.Errorf("starting draft: %w", err)
		}
		return nil
	})
	return id, err
}

// Finish replaces what was reserved with what was used.
func (r *DraftRepo) Finish(ctx context.Context, hh domain.HouseholdID, id uuid.UUID, end DraftEnd) error {
	outcome := "failed"
	if end.Drafted {
		outcome = "drafted"
	}
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE species_drafts SET outcome = $3, input_tokens = $4, output_tokens = $5, cost_micros = $6
			WHERE id = $1 AND household_id = $2`,
			id, uuid.UUID(hh), outcome, end.InputTokens, end.OutputTokens, end.Cost)
		if err != nil {
			return fmt.Errorf("finishing draft: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// Count is how much of its allowance hh has used since then.
func (r *DraftRepo) Count(ctx context.Context, hh domain.HouseholdID, since, now time.Time) (int, error) {
	var n int
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var err error
		n, err = countDrafts(ctx, tx, hh, since, now)
		return err
	})
	return n, err
}

// Spent is what every household's drafts have cost in now's month, with what is
// reserved for the ones that have not ended.
func (r *DraftRepo) Spent(ctx context.Context, now time.Time) (int64, error) {
	var spent int64
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var err error
		spent, err = spentOnDrafts(ctx, tx, now)
		return err
	})
	return spent, err
}

func countDrafts(ctx context.Context, tx pgx.Tx, hh domain.HouseholdID, since, now time.Time) (int, error) {
	var n int
	if err := tx.QueryRow(ctx, `
		SELECT count(*) FROM species_drafts
		WHERE household_id = $1 AND counted AND started_at >= $2
			AND (outcome = 'drafted' OR (outcome IS NULL AND started_at > $3))`,
		uuid.UUID(hh), since, now.Add(-draftGivenUp)).Scan(&n); err != nil {
		return 0, fmt.Errorf("counting drafts: %w", err)
	}
	return n, nil
}

func spentOnDrafts(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	y, m, _ := now.UTC().Date()
	var spent int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(cost_micros), 0)::bigint FROM species_drafts WHERE started_at >= $1`,
		time.Date(y, m, 1, 0, 0, 0, 0, time.UTC)).Scan(&spent); err != nil {
		return 0, fmt.Errorf("adding up what drafts cost: %w", err)
	}
	return spent, nil
}
