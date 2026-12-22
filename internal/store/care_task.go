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

type CareTaskRepo struct {
	pool *pgxpool.Pool
}

func NewCareTaskRepo(pool *pgxpool.Pool) *CareTaskRepo {
	return &CareTaskRepo{pool: pool}
}

func (r *CareTaskRepo) List(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]CareTask, error) {
	var out []CareTask
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+careTaskColumnsPrefixed+`
			FROM care_tasks t
			JOIN plants p ON p.id = t.plant_id
			WHERE t.plant_id = $1 AND p.household_id = $2
			ORDER BY t.task_slug`, plantID, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing care tasks: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			t, err := scanCareTask(rows)
			if err != nil {
				return fmt.Errorf("listing care tasks: %w", err)
			}
			out = append(out, t)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing care tasks: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []CareTask{}
	}
	return out, nil
}

func (r *CareTaskRepo) Upsert(ctx context.Context, hh domain.HouseholdID, t CareTask) (CareTask, error) {
	var out CareTask
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO care_tasks (plant_id, task_slug, enabled, interval_days_override, snoozed_until)
			SELECT p.id, $3::text, $4::boolean, $5::int, $6::date
			FROM plants p
			WHERE p.id = $1 AND p.household_id = $2
			ON CONFLICT (plant_id, task_slug) DO UPDATE SET
				enabled = EXCLUDED.enabled,
				interval_days_override = EXCLUDED.interval_days_override,
				snoozed_until = EXCLUDED.snoozed_until
			RETURNING `+careTaskColumns,
			t.PlantID, uuid.UUID(hh), t.TaskSlug, t.Enabled, t.IntervalDaysOverride, dateArg(t.SnoozedUntil))
		got, err := scanCareTask(row)
		if err != nil {
			return fmt.Errorf("upserting care task: %w", mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

func (r *CareTaskRepo) Enable(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, taskSlug string) error {
	return r.setEnabled(ctx, hh, plantID, taskSlug, true)
}

func (r *CareTaskRepo) Disable(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, taskSlug string) error {
	return r.setEnabled(ctx, hh, plantID, taskSlug, false)
}

func (r *CareTaskRepo) setEnabled(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, taskSlug string, enabled bool) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO care_tasks (plant_id, task_slug, enabled)
			SELECT p.id, $3::text, $4::boolean
			FROM plants p
			WHERE p.id = $1 AND p.household_id = $2
			ON CONFLICT (plant_id, task_slug) DO UPDATE SET enabled = EXCLUDED.enabled`,
			plantID, uuid.UUID(hh), taskSlug, enabled)
		if err != nil {
			return fmt.Errorf("setting care task enabled: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (r *CareTaskRepo) Snooze(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, taskSlug string, until *domain.Date) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			INSERT INTO care_tasks (plant_id, task_slug, snoozed_until)
			SELECT p.id, $3::text, $4::date
			FROM plants p
			WHERE p.id = $1 AND p.household_id = $2
			ON CONFLICT (plant_id, task_slug) DO UPDATE SET snoozed_until = EXCLUDED.snoozed_until`,
			plantID, uuid.UUID(hh), taskSlug, dateArg(until))
		if err != nil {
			return fmt.Errorf("snoozing care task: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

const careTaskColumns = `id, plant_id, task_slug, enabled, interval_days_override, snoozed_until`

const careTaskColumnsPrefixed = `t.id, t.plant_id, t.task_slug, t.enabled, t.interval_days_override, t.snoozed_until`

func scanCareTask(row speciesScanner) (CareTask, error) {
	var (
		t     CareTask
		until *time.Time
	)
	if err := row.Scan(&t.ID, &t.PlantID, &t.TaskSlug, &t.Enabled, &t.IntervalDaysOverride, &until); err != nil {
		return CareTask{}, err
	}
	t.SnoozedUntil = optionalDate(until)
	return t, nil
}

// ListForPlants is the batch form of List. The dashboard schedules every plant
// on one render, so a per-plant query there is one round trip per plant. Ids of
// plants outside hh are dropped without an error.
func (r *CareTaskRepo) ListForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]CareTask, error) {
	out := map[uuid.UUID][]CareTask{}
	if len(plantIDs) == 0 {
		return out, nil
	}
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+careTaskColumnsPrefixed+`
			FROM care_tasks t
			JOIN plants p ON p.id = t.plant_id
			WHERE t.plant_id = ANY($1) AND p.household_id = $2
			ORDER BY t.plant_id, t.task_slug`, plantIDs, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing care tasks: %w", err)
		}
		defer rows.Close()
		clear(out)
		for rows.Next() {
			t, err := scanCareTask(rows)
			if err != nil {
				return fmt.Errorf("listing care tasks: %w", err)
			}
			out[t.PlantID] = append(out[t.PlantID], t)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing care tasks: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
