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

type CareEventRepo struct {
	pool *pgxpool.Pool
}

func NewCareEventRepo(pool *pgxpool.Pool) *CareEventRepo {
	return &CareEventRepo{pool: pool}
}

// The insert itself proves hh owns the plant: a separate check would leave a window before the write.
func (r *CareEventRepo) Add(ctx context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, error) {
	var out domain.CareEvent
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			INSERT INTO care_events (plant_id, kind, task_slug, done_at, note, source)
			SELECT p.id, $3::text, $4::text, $5::timestamptz, $6::text, $7::text
			FROM plants p
			WHERE p.id = $1 AND p.household_id = $2
			RETURNING `+careEventColumns,
			e.PlantID, uuid.UUID(hh), string(e.Kind), e.TaskSlug, e.DoneAt, e.Note, e.Source)
		got, err := scanCareEvent(row)
		if err != nil {
			return fmt.Errorf("adding care event: %w", mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

func (r *CareEventRepo) Void(ctx context.Context, hh domain.HouseholdID, id int64) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE care_events e SET voided_at = now()
			FROM plants p
			WHERE e.id = $1 AND e.voided_at IS NULL
				AND p.id = e.plant_id AND p.household_id = $2`, id, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("voiding care event: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// LatestByKind returns the newest non-voided event for each distinct (kind,
// task_slug) pair — not each kind alone. A NULL task_slug is its own group per
// kind (the legacy bucket a pre-migration event falls into); a real slug is
// its own group regardless of kind, since a slug belongs to exactly one
// species task. Two tasks sharing a kind — lavender's two prunings — therefore
// keep independent "last done" dates instead of one collapsing onto the other.
func (r *CareEventRepo) LatestByKind(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error) {
	var out []domain.CareEvent
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT ON (e.kind, e.task_slug) `+careEventColumnsPrefixed+`
			FROM care_events e
			JOIN plants p ON p.id = e.plant_id
			WHERE e.plant_id = $1 AND p.household_id = $2 AND e.voided_at IS NULL
			ORDER BY e.kind, e.task_slug, e.done_at DESC, e.id DESC`, plantID, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("latest care events: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			e, err := scanCareEvent(rows)
			if err != nil {
				return fmt.Errorf("latest care events: %w", err)
			}
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("latest care events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domain.CareEvent{}
	}
	return out, nil
}

func (r *CareEventRepo) SinceDate(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, kind domain.TaskKind, from domain.Date) ([]domain.CareEvent, error) {
	var out []domain.CareEvent
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+careEventColumnsPrefixed+`
			FROM care_events e
			JOIN plants p ON p.id = e.plant_id
			WHERE e.plant_id = $1 AND p.household_id = $2 AND e.kind = $3 AND e.done_at >= $4
			ORDER BY e.done_at ASC, e.id ASC`,
			plantID, uuid.UUID(hh), string(kind), civilDate(from))
		if err != nil {
			return fmt.Errorf("listing care events: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			e, err := scanCareEvent(rows)
			if err != nil {
				return fmt.Errorf("listing care events: %w", err)
			}
			out = append(out, e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing care events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domain.CareEvent{}
	}
	return out, nil
}

const careEventColumns = `id, plant_id, kind, task_slug, done_at, note, source, voided_at`

const careEventColumnsPrefixed = `e.id, e.plant_id, e.kind, e.task_slug, e.done_at, e.note, e.source, e.voided_at`

func scanCareEvent(row speciesScanner) (domain.CareEvent, error) {
	var (
		e        domain.CareEvent
		kind     string
		taskSlug *string
		voided   *time.Time
	)
	if err := row.Scan(&e.ID, &e.PlantID, &kind, &taskSlug, &e.DoneAt, &e.Note, &e.Source, &voided); err != nil {
		return domain.CareEvent{}, err
	}
	e.Kind = domain.TaskKind(kind)
	e.TaskSlug = taskSlug
	e.VoidedAt = voided
	return e, nil
}

// LatestByKindForPlants is the batch form of LatestByKind: the newest
// non-voided event per (plant, kind, task_slug) for every plant named. Ids of
// plants outside hh are dropped without an error.
func (r *CareEventRepo) LatestByKindForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error) {
	out := map[uuid.UUID][]domain.CareEvent{}
	if len(plantIDs) == 0 {
		return out, nil
	}
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT DISTINCT ON (e.plant_id, e.kind, e.task_slug) `+careEventColumnsPrefixed+`
			FROM care_events e
			JOIN plants p ON p.id = e.plant_id
			WHERE e.plant_id = ANY($1) AND p.household_id = $2 AND e.voided_at IS NULL
			ORDER BY e.plant_id, e.kind, e.task_slug, e.done_at DESC, e.id DESC`, plantIDs, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("latest care events: %w", err)
		}
		defer rows.Close()
		clear(out)
		for rows.Next() {
			e, err := scanCareEvent(rows)
			if err != nil {
				return fmt.Errorf("latest care events: %w", err)
			}
			out[e.PlantID] = append(out[e.PlantID], e)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("latest care events: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
