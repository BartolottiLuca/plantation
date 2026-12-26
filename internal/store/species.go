package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// uniqueViolation is SQLSTATE 23505.
const uniqueViolation = "23505"

type SpeciesRepo struct {
	pool *pgxpool.Pool
}

func NewSpeciesRepo(pool *pgxpool.Pool) *SpeciesRepo {
	return &SpeciesRepo{pool: pool}
}

// Create stores a species private to hh. A slug hh can already see, its own or a
// shared one, returns ErrConflict: quietly replacing or shadowing the species
// behind existing plants is never what a form submission means.
func (r *SpeciesRepo) Create(ctx context.Context, hh domain.HouseholdID, s domain.Species) (domain.Species, error) {
	var out domain.Species
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		_, err := findBySlug(ctx, tx, hh, s.Slug)
		if err == nil {
			return fmt.Errorf("creating species %s: %w", s.Slug, ErrConflict)
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		out, err = insertSpecies(ctx, tx, &hh, s)
		return err
	})
	return out, err
}

// CreateShared adds a species to the shared catalog. Only the operator may.
func (r *SpeciesRepo) CreateShared(ctx context.Context, s domain.Species) (domain.Species, error) {
	var out domain.Species
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		var err error
		out, err = insertSpecies(ctx, tx, nil, s)
		return err
	})
	return out, err
}

func insertSpecies(ctx context.Context, tx pgx.Tx, owner *domain.HouseholdID, s domain.Species) (domain.Species, error) {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `
		INSERT INTO species (
			household_id, slug, common_name, scientific_name, description, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days,
			dormant_months, dormancy_factor, min_temp_c, frost_tender,
			care_advice, retired, origin, ai_model, ai_drafted_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8,
			$9, $10, $11,
			$12, $13, $14, $15,
			$16, $17, $18, $19, $20, now()
		) RETURNING id`,
		(*uuid.UUID)(owner), s.Slug, s.CommonName, s.ScientificName, s.Description,
		s.Kc, string(s.Substrate), s.MAD,
		s.BaseIntervalDays, s.MinIntervalDays, s.MaxIntervalDays,
		monthsToInts(s.DormantMonths), s.DormancyFactor, s.MinTempC, s.FrostTender,
		s.CareAdvice, s.Retired, originOrManual(s.Origin), nullIfEmpty(s.AIModel), s.AIDraftedAt,
	).Scan(&id)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == uniqueViolation {
			err = ErrConflict
		}
		return domain.Species{}, fmt.Errorf("creating species %s: %w", s.Slug, err)
	}
	if err := insertTasks(ctx, tx, id, s.Tasks); err != nil {
		return domain.Species{}, err
	}
	return getSpecies(ctx, tx, owner, id)
}

// Update overwrites one of hh's private species and replaces its task list. A
// shared species is ErrNotFound here. Slug and provenance are not touched: an
// edit does not change who first wrote the record. Tasks are deleted and
// reinserted because nothing references species_tasks by key — care events and
// per-plant controls carry the task slug as plain text — so a task the form
// keeps under the same slug is indistinguishable from one never removed.
func (r *SpeciesRepo) Update(ctx context.Context, hh domain.HouseholdID, s domain.Species) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		return updateSpecies(ctx, tx, &hh, s)
	})
}

// UpdateShared is Update for the shared catalog. Only the operator may.
func (r *SpeciesRepo) UpdateShared(ctx context.Context, s domain.Species) error {
	return asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		return updateSpecies(ctx, tx, nil, s)
	})
}

func updateSpecies(ctx context.Context, tx pgx.Tx, owner *domain.HouseholdID, s domain.Species) error {
	tag, err := tx.Exec(ctx, `
		UPDATE species SET
			common_name = $3, scientific_name = $4, description = $5,
			kc = $6, substrate = $7, mad = $8,
			base_interval_days = $9, min_interval_days = $10, max_interval_days = $11,
			dormant_months = $12, dormancy_factor = $13, min_temp_c = $14, frost_tender = $15,
			care_advice = $16, retired = $17, updated_at = now()
		WHERE id = $1 AND household_id IS NOT DISTINCT FROM $2`,
		s.ID, (*uuid.UUID)(owner), s.CommonName, s.ScientificName, s.Description,
		s.Kc, string(s.Substrate), s.MAD,
		s.BaseIntervalDays, s.MinIntervalDays, s.MaxIntervalDays,
		monthsToInts(s.DormantMonths), s.DormancyFactor, s.MinTempC, s.FrostTender,
		s.CareAdvice, s.Retired,
	)
	if err != nil {
		return fmt.Errorf("updating species %s: %w", s.ID, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("updating species %s: %w", s.ID, ErrNotFound)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM species_tasks WHERE species_id = $1`, s.ID); err != nil {
		return fmt.Errorf("clearing tasks for species %s: %w", s.ID, err)
	}
	return insertTasks(ctx, tx, s.ID, s.Tasks)
}

func insertTasks(ctx context.Context, tx pgx.Tx, species uuid.UUID, tasks []domain.SpeciesTask) error {
	for i, task := range tasks {
		_, err := tx.Exec(ctx, `
			INSERT INTO species_tasks
				(species_id, slug, kind, label, interval_days, active_months, sort_order, only_in)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			species, task.Slug, string(task.Kind), task.Label,
			task.IntervalDays, monthsToInts(task.ActiveMonths), i, nullIfEmpty(string(task.OnlyIn)))
		if err != nil {
			return fmt.Errorf("inserting task %s for species %s: %w", task.Slug, species, err)
		}
	}
	return nil
}

// List returns the species hh can use: the shared catalog and its own.
func (r *SpeciesRepo) List(ctx context.Context, hh domain.HouseholdID) ([]domain.Species, error) {
	var out []domain.Species
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, speciesSelect+speciesVisible+" ORDER BY slug, household_id NULLS LAST", uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing species: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			s, err := scanSpecies(rows)
			if err != nil {
				return fmt.Errorf("listing species: %w", err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing species: %w", err)
		}
		return attachTasks(ctx, tx, out)
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []domain.Species{}
	}
	return out, nil
}

func (r *SpeciesRepo) Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Species, error) {
	var out domain.Species
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var err error
		out, err = getSpecies(ctx, tx, &hh, id)
		return err
	})
	return out, err
}

// FindBySlug returns the species a slug means to hh: its own before a shared one.
func (r *SpeciesRepo) FindBySlug(ctx context.Context, hh domain.HouseholdID, slug string) (domain.Species, error) {
	var out domain.Species
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var err error
		out, err = findBySlug(ctx, tx, hh, slug)
		return err
	})
	return out, err
}

func getSpecies(ctx context.Context, tx pgx.Tx, reader *domain.HouseholdID, id uuid.UUID) (domain.Species, error) {
	return oneSpecies(ctx, tx, " AND id = $2", (*uuid.UUID)(reader), id)
}

func findBySlug(ctx context.Context, tx pgx.Tx, hh domain.HouseholdID, slug string) (domain.Species, error) {
	return oneSpecies(ctx, tx, " AND slug = $2 ORDER BY household_id NULLS LAST LIMIT 1", uuid.UUID(hh), slug)
}

func oneSpecies(ctx context.Context, tx pgx.Tx, which string, args ...any) (domain.Species, error) {
	s, err := scanSpecies(tx.QueryRow(ctx, speciesSelect+speciesVisible+which, args...))
	if err != nil {
		return domain.Species{}, fmt.Errorf("getting species: %w", mapNoRows(err))
	}
	one := []domain.Species{s}
	if err := attachTasks(ctx, tx, one); err != nil {
		return domain.Species{}, fmt.Errorf("getting species: %w", err)
	}
	return one[0], nil
}

const speciesSelect = `
	SELECT id, household_id, slug, common_name, scientific_name, description, kc, substrate, mad,
		base_interval_days, min_interval_days, max_interval_days,
		dormant_months, dormancy_factor, min_temp_c, frost_tender,
		care_advice, retired, origin, ai_model, ai_drafted_at
	FROM species`

// speciesVisible is SPEC §17's rule for what household $1 can use.
const speciesVisible = ` WHERE (household_id IS NULL OR household_id = $1)`

const speciesTasksSelect = `
	SELECT species_id, slug, kind, label, interval_days, active_months, only_in
	FROM species_tasks`

type speciesScanner interface {
	Scan(dest ...any) error
}

func scanSpecies(row speciesScanner) (domain.Species, error) {
	var (
		s         domain.Species
		owner     *uuid.UUID
		substrate string
		dormant   []int32
		origin    string
		aiModel   *string
	)
	err := row.Scan(
		&s.ID, &owner, &s.Slug, &s.CommonName, &s.ScientificName, &s.Description, &s.Kc, &substrate, &s.MAD,
		&s.BaseIntervalDays, &s.MinIntervalDays, &s.MaxIntervalDays,
		&dormant, &s.DormancyFactor, &s.MinTempC, &s.FrostTender,
		&s.CareAdvice, &s.Retired, &origin, &aiModel, &s.AIDraftedAt,
	)
	if err != nil {
		return domain.Species{}, err
	}
	s.HouseholdID = (*domain.HouseholdID)(owner)
	s.Origin = domain.SpeciesOrigin(origin)
	if aiModel != nil {
		s.AIModel = *aiModel
	}
	s.Substrate = domain.SubstrateKind(substrate)
	s.DormantMonths = intsToMonths(dormant)
	return s, nil
}

// attachTasks batch-loads species_tasks for every species in the slice and
// sets each one's Tasks field. species_tasks is one-to-many, so it cannot be
// joined into the single-row species query without duplicating species rows.
func attachTasks(ctx context.Context, tx pgx.Tx, species []domain.Species) error {
	ids := make([]uuid.UUID, len(species))
	for i, s := range species {
		ids[i] = s.ID
	}
	tasks, err := loadTasks(ctx, tx, ids)
	if err != nil {
		return err
	}
	for i := range species {
		species[i].Tasks = tasks[species[i].ID]
	}
	return nil
}

func loadTasks(ctx context.Context, tx pgx.Tx, species []uuid.UUID) (map[uuid.UUID][]domain.SpeciesTask, error) {
	out := map[uuid.UUID][]domain.SpeciesTask{}
	if len(species) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, speciesTasksSelect+`
		WHERE species_id = ANY($1)
		ORDER BY species_id, sort_order`, species)
	if err != nil {
		return nil, fmt.Errorf("listing species tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			species uuid.UUID
			t       domain.SpeciesTask
			kind    string
			months  []int32
			onlyIn  *string
		)
		if err := rows.Scan(&species, &t.Slug, &kind, &t.Label, &t.IntervalDays, &months, &onlyIn); err != nil {
			return nil, fmt.Errorf("listing species tasks: %w", err)
		}
		t.Kind = domain.TaskKind(kind)
		t.ActiveMonths = intsToMonths(months)
		if onlyIn != nil {
			t.OnlyIn = domain.Location(*onlyIn)
		}
		out[species] = append(out[species], t)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing species tasks: %w", err)
	}
	return out, nil
}

func originOrManual(o domain.SpeciesOrigin) string {
	if o == "" {
		return string(domain.OriginManual)
	}
	return string(o)
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
