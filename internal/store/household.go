package store

import (
	"context"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type HouseholdRepo struct {
	pool *pgxpool.Pool
}

func NewHouseholdRepo(pool *pgxpool.Pool) *HouseholdRepo {
	return &HouseholdRepo{pool: pool}
}

func (r *HouseholdRepo) Create(ctx context.Context, name string) (domain.Household, error) {
	var out domain.Household
	err := Retry(ctx, func(ctx context.Context) error {
		got, err := scanHousehold(r.pool.QueryRow(ctx, `
			INSERT INTO households (name) VALUES ($1)
			RETURNING id, name, created_at`, name))
		if err != nil {
			return fmt.Errorf("creating household: %w", err)
		}
		out = got
		return nil
	})
	return out, err
}

func (r *HouseholdRepo) Get(ctx context.Context, id domain.HouseholdID) (domain.Household, error) {
	var out domain.Household
	err := Retry(ctx, func(ctx context.Context) error {
		got, err := scanHousehold(r.pool.QueryRow(ctx, `
			SELECT id, name, created_at FROM households WHERE id = $1`, uuid.UUID(id)))
		if err != nil {
			return fmt.Errorf("getting household %s: %w", id, mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

// List is oldest first: the order the scheduler serves households in (SPEC §9).
func (r *HouseholdRepo) List(ctx context.Context) ([]domain.Household, error) {
	var out []domain.Household
	err := Retry(ctx, func(ctx context.Context) error {
		rows, err := r.pool.Query(ctx, `
			SELECT id, name, created_at FROM households ORDER BY created_at, id`)
		if err != nil {
			return fmt.Errorf("listing households: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			h, err := scanHousehold(rows)
			if err != nil {
				return fmt.Errorf("listing households: %w", err)
			}
			out = append(out, h)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing households: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domain.Household{}
	}
	return out, nil
}

func scanHousehold(row speciesScanner) (domain.Household, error) {
	var (
		h  domain.Household
		id uuid.UUID
	)
	if err := row.Scan(&id, &h.Name, &h.CreatedAt); err != nil {
		return domain.Household{}, err
	}
	h.ID = domain.HouseholdID(id)
	return h, nil
}
