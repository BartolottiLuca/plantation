package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PlantRepo struct {
	pool *pgxpool.Pool
}

func NewPlantRepo(pool *pgxpool.Pool) *PlantRepo {
	return &PlantRepo{pool: pool}
}

// Create answers ErrNotFound when hh cannot see the plant's species or has no
// such room. The insert itself checks them (SPEC §5).
func (r *PlantRepo) Create(ctx context.Context, hh domain.HouseholdID, p domain.Plant) (domain.Plant, error) {
	var out domain.Plant
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var id any
		if p.ID != uuid.Nil {
			id = p.ID
		}
		args := append(append([]any{id}, plantArgs(p)...), uuid.UUID(hh))
		row := tx.QueryRow(ctx, `
			INSERT INTO plants (
				id, name, species_id, location, place, room_id, pot_diameter_cm,
				f_exposure, f_rain, acquired_at, active, notes,
				kc_override, mad_override, substrate_override,
				base_interval_days_override, min_interval_days_override, max_interval_days_override,
				household_id
			)
			SELECT
				COALESCE($1::uuid, gen_random_uuid()), $2::text, s.id, $4::text, $5::text, $6::uuid, $7::int,
				$8::float8, $9::float8, $10::timestamptz, $11::boolean, $12::text,
				$13::float8, $14::float8, $15::text,
				$16::int, $17::int, $18::int,
				$19::uuid
			FROM species s
			WHERE s.id = $3 AND (s.household_id IS NULL OR s.household_id = $19)
				AND `+roomIsTheirs+`
			RETURNING `+plantColumns, args...)
		got, err := scanPlant(row)
		if err != nil {
			return fmt.Errorf("creating plant: %w", mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

func (r *PlantRepo) Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Plant, error) {
	var p domain.Plant
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `
			SELECT `+plantColumns+` FROM plants WHERE id = $1 AND household_id = $2`, id, uuid.UUID(hh))
		got, err := scanPlant(row)
		if err != nil {
			return fmt.Errorf("getting plant: %w", mapNoRows(err))
		}
		p = got
		return nil
	})
	return p, err
}

// Update answers ErrNotFound for another household's plant, species or room.
func (r *PlantRepo) Update(ctx context.Context, hh domain.HouseholdID, p domain.Plant) error {
	args := append(append([]any{p.ID}, plantArgs(p)...), uuid.UUID(hh))
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE plants SET
				name = $2, species_id = $3, location = $4, place = $5, room_id = $6,
				pot_diameter_cm = $7, f_exposure = $8, f_rain = $9, acquired_at = $10,
				active = $11, notes = $12, kc_override = $13, mad_override = $14,
				substrate_override = $15, base_interval_days_override = $16,
				min_interval_days_override = $17, max_interval_days_override = $18,
				updated_at = now()
			WHERE id = $1 AND household_id = $19
				AND EXISTS (SELECT 1 FROM species s
					WHERE s.id = $3 AND (s.household_id IS NULL OR s.household_id = $19))
				AND `+roomIsTheirs, args...)
		if err != nil {
			return fmt.Errorf("updating plant: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (r *PlantRepo) Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
			UPDATE plants SET active = false, updated_at = now()
			WHERE id = $1 AND household_id = $2`, id, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("deleting plant: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

func (r *PlantRepo) List(ctx context.Context, hh domain.HouseholdID) ([]PlantWithSpecies, error) {
	var out []PlantWithSpecies
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT `+plantColumnsPrefixed("p")+`,
				s.id, s.household_id, s.slug, s.common_name, s.scientific_name, s.description, s.kc, s.substrate, s.mad,
				s.base_interval_days, s.min_interval_days, s.max_interval_days,
				s.dormant_months, s.dormancy_factor, s.min_temp_c, s.frost_tender,
				s.care_advice, s.retired
			FROM plants p
			JOIN species s ON s.id = p.species_id
			WHERE p.household_id = $1
			ORDER BY p.name, p.id`, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing plants: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			row, err := scanPlantWithSpecies(rows)
			if err != nil {
				return fmt.Errorf("listing plants: %w", err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("listing plants: %w", err)
		}
		// species_tasks is one-to-many and cannot be joined into the row above
		// without duplicating plants, so it is attached in a second batch query —
		// the same pattern SpeciesRepo.List uses, and still one query, not one
		// per plant.
		species := make([]domain.Species, len(out))
		for i := range out {
			species[i] = out[i].Species
		}
		if err := attachTasks(ctx, tx, species); err != nil {
			return fmt.Errorf("listing plants: %w", err)
		}
		for i := range out {
			out[i].Species.Tasks = species[i].Tasks
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []PlantWithSpecies{}
	}
	return out, nil
}

// roomIsTheirs reads the arguments of the two statements that write a plant.
const roomIsTheirs = `($6::uuid IS NULL OR EXISTS (SELECT 1 FROM rooms r WHERE r.id = $6 AND r.household_id = $19))`

const plantColumns = `
	id, name, species_id, location, place, room_id, pot_diameter_cm,
	f_exposure, f_rain, acquired_at, active, notes,
	kc_override, mad_override, substrate_override,
	base_interval_days_override, min_interval_days_override, max_interval_days_override`

func plantColumnsPrefixed(alias string) string {
	return alias + `.id, ` + alias + `.name, ` + alias + `.species_id, ` + alias + `.location, ` +
		alias + `.place, ` + alias + `.room_id, ` + alias + `.pot_diameter_cm, ` +
		alias + `.f_exposure, ` + alias + `.f_rain, ` + alias + `.acquired_at, ` +
		alias + `.active, ` + alias + `.notes, ` +
		alias + `.kc_override, ` + alias + `.mad_override, ` + alias + `.substrate_override, ` +
		alias + `.base_interval_days_override, ` + alias + `.min_interval_days_override, ` +
		alias + `.max_interval_days_override`
}

func plantArgs(p domain.Plant) []any {
	var substrate any
	if p.Overrides.Substrate != nil {
		substrate = string(*p.Overrides.Substrate)
	}
	return []any{
		p.Name, p.SpeciesID, string(p.Location), p.Place, p.RoomID, potArg(p),
		p.FExposure, p.FRain, p.AcquiredAt, p.Active, p.Notes,
		p.Overrides.Kc, p.Overrides.MAD, substrate,
		p.Overrides.BaseIntervalDays, p.Overrides.MinIntervalDays, p.Overrides.MaxIntervalDays,
	}
}

func potArg(p domain.Plant) any {
	if p.InGround {
		return nil
	}
	return p.PotDiameterCM
}

func scanPlant(row speciesScanner) (domain.Plant, error) {
	var (
		p         domain.Plant
		location  string
		substrate *string
		pot       sql.NullInt32
	)
	err := row.Scan(
		&p.ID, &p.Name, &p.SpeciesID, &location, &p.Place, &p.RoomID, &pot,
		&p.FExposure, &p.FRain, &p.AcquiredAt, &p.Active, &p.Notes,
		&p.Overrides.Kc, &p.Overrides.MAD, &substrate,
		&p.Overrides.BaseIntervalDays, &p.Overrides.MinIntervalDays, &p.Overrides.MaxIntervalDays,
	)
	if err != nil {
		return domain.Plant{}, err
	}
	p.Location = domain.Location(location)
	applyPot(&p, pot)
	if substrate != nil {
		s := domain.SubstrateKind(*substrate)
		p.Overrides.Substrate = &s
	}
	return p, nil
}

func applyPot(p *domain.Plant, pot sql.NullInt32) {
	if !pot.Valid {
		p.InGround = true
		return
	}
	p.PotDiameterCM = int(pot.Int32)
}

func scanPlantWithSpecies(row speciesScanner) (PlantWithSpecies, error) {
	var (
		p          domain.Plant
		location   string
		substrate  *string
		pot        sql.NullInt32
		s          domain.Species
		owner      *uuid.UUID
		sSubstrate string
		dormant    []int32
	)
	err := row.Scan(
		&p.ID, &p.Name, &p.SpeciesID, &location, &p.Place, &p.RoomID, &pot,
		&p.FExposure, &p.FRain, &p.AcquiredAt, &p.Active, &p.Notes,
		&p.Overrides.Kc, &p.Overrides.MAD, &substrate,
		&p.Overrides.BaseIntervalDays, &p.Overrides.MinIntervalDays, &p.Overrides.MaxIntervalDays,
		&s.ID, &owner, &s.Slug, &s.CommonName, &s.ScientificName, &s.Description, &s.Kc, &sSubstrate, &s.MAD,
		&s.BaseIntervalDays, &s.MinIntervalDays, &s.MaxIntervalDays,
		&dormant, &s.DormancyFactor, &s.MinTempC, &s.FrostTender,
		&s.CareAdvice, &s.Retired,
	)
	if err != nil {
		return PlantWithSpecies{}, err
	}
	p.Location = domain.Location(location)
	applyPot(&p, pot)
	if substrate != nil {
		sk := domain.SubstrateKind(*substrate)
		p.Overrides.Substrate = &sk
	}
	s.HouseholdID = (*domain.HouseholdID)(owner)
	s.Substrate = domain.SubstrateKind(sSubstrate)
	s.DormantMonths = intsToMonths(dormant)
	// s.Tasks is attached by the caller (PlantRepo.List, or GetWithSpecies if
	// one exists) in a batch query — species_tasks is one-to-many and cannot
	// be scanned out of this single plant/species row.
	return PlantWithSpecies{Plant: p, Species: s}, nil
}
