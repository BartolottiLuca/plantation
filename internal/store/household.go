package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

type HouseholdRepo struct {
	pool *pgxpool.Pool
}

func NewHouseholdRepo(pool *pgxpool.Pool) *HouseholdRepo {
	return &HouseholdRepo{pool: pool}
}

// Create writes a household and its settings together, so none exists without them.
func (r *HouseholdRepo) Create(ctx context.Context, name string, settings domain.HouseholdSettings) (domain.Household, error) {
	var out domain.Household
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		id, err := insertHousehold(ctx, tx, name, settings)
		if err != nil {
			return err
		}
		got, err := scanHousehold(tx.QueryRow(ctx, householdSelect+` WHERE h.id = $1`, uuid.UUID(id)))
		out = got
		return err
	})
	if err != nil {
		return domain.Household{}, fmt.Errorf("creating household: %w", err)
	}
	return out, nil
}

func (r *HouseholdRepo) Get(ctx context.Context, id domain.HouseholdID) (domain.Household, error) {
	var out domain.Household
	err := asHousehold(ctx, r.pool, id, func(tx pgx.Tx) error {
		got, err := scanHousehold(tx.QueryRow(ctx, householdSelect+` WHERE h.id = $1`, uuid.UUID(id)))
		if err != nil {
			return fmt.Errorf("getting household %s: %w", id, mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

// List is oldest first: the order the scheduler serves households in (SPEC §9).
// It can return households and an error together: one household whose settings
// cannot be used is named in the error and left out, and the rest are returned.
func (r *HouseholdRepo) List(ctx context.Context) ([]domain.Household, error) {
	var (
		out      []domain.Household
		unusable []error
	)
	err := asEveryone(ctx, r.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, householdSelect+` ORDER BY h.created_at, h.id`)
		if err != nil {
			return fmt.Errorf("listing households: %w", err)
		}
		defer rows.Close()
		out, unusable = out[:0], nil
		for rows.Next() {
			h, err := scanHousehold(rows)
			var bad *unusableSettingsError
			if errors.As(err, &bad) {
				unusable = append(unusable, err)
				continue
			}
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
	return out, errors.Join(unusable...)
}

// UpdateSettings replaces every setting of a household.
func (r *HouseholdRepo) UpdateSettings(ctx context.Context, hh domain.HouseholdID, settings domain.HouseholdSettings) error {
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		if err := checkZone(ctx, tx, settings.Zone); err != nil {
			return err
		}
		lat, lon := coordinateArgs(settings.Coordinates)
		tag, err := tx.Exec(ctx, `
			UPDATE household_settings
			SET timezone = $2, digest_hour = $3, latitude = $4, longitude = $5, updated_at = now()
			WHERE household_id = $1`,
			uuid.UUID(hh), settings.Zone.String(), settings.DigestHour, lat, lon)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("updating settings of household %s: %w", hh, err)
	}
	return nil
}

// HasSettings reports whether the household's settings exist, so cmd knows if
// the seeds are still needed.
func (r *HouseholdRepo) HasSettings(ctx context.Context, hh domain.HouseholdID) (bool, error) {
	var ok bool
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM household_settings WHERE household_id = $1)`,
			uuid.UUID(hh)).Scan(&ok)
	})
	if err != nil {
		return false, fmt.Errorf("checking settings of household %s: %w", hh, err)
	}
	return ok, nil
}

// ImportSettings gives a household its first settings, and its webhook when
// there is one. A household that already has settings is left alone, webhook
// included: one removed on the settings page must not return at the next boot.
func (r *HouseholdRepo) ImportSettings(ctx context.Context, hh domain.HouseholdID, settings domain.HouseholdSettings, webhook string) (bool, error) {
	var imported bool
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		var err error
		imported, err = insertSettings(ctx, tx, hh, settings)
		if err != nil || !imported || webhook == "" {
			return err
		}
		return setWebhook(ctx, tx, hh, webhook)
	})
	if err != nil {
		return false, fmt.Errorf("importing settings of household %s: %w", hh, err)
	}
	return imported, nil
}

func insertHousehold(ctx context.Context, tx pgx.Tx, name string, settings domain.HouseholdSettings) (domain.HouseholdID, error) {
	var id uuid.UUID
	if err := tx.QueryRow(ctx, `INSERT INTO households (name) VALUES ($1) RETURNING id`, name).Scan(&id); err != nil {
		return domain.HouseholdID{}, err
	}
	_, err := insertSettings(ctx, tx, domain.HouseholdID(id), settings)
	return domain.HouseholdID(id), err
}

func insertSettings(ctx context.Context, tx pgx.Tx, hh domain.HouseholdID, s domain.HouseholdSettings) (bool, error) {
	if err := checkZone(ctx, tx, s.Zone); err != nil {
		return false, err
	}
	lat, lon := coordinateArgs(s.Coordinates)
	tag, err := tx.Exec(ctx, `
		INSERT INTO household_settings (household_id, timezone, digest_hour, latitude, longitude)
		VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (household_id) DO NOTHING`,
		uuid.UUID(hh), s.Zone.String(), s.DigestHour, lat, lon)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func checkZone(ctx context.Context, tx pgx.Tx, zone *time.Location) error {
	if zone == nil {
		return ErrInvalidTimezone
	}
	if _, err := loadZone(zone.String()); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `SELECT now() AT TIME ZONE $1`, zone.String()); err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "22023" {
			return fmt.Errorf("%w: %q", ErrInvalidTimezone, zone)
		}
		return fmt.Errorf("checking timezone: %w", err)
	}
	return nil
}

// loadZone refuses the two names time.LoadLocation takes to mean something
// other than a place.
func loadZone(name string) (*time.Location, error) {
	if name == "" || name == "Local" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidTimezone, name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("%w: %q", ErrInvalidTimezone, name)
	}
	return loc, nil
}

func coordinateArgs(c *domain.Coordinates) (lat, lon *float64) {
	if c == nil {
		return nil, nil
	}
	a, b := round3(c.Lat), round3(c.Lon)
	return &a, &b
}

// round3 goes through the text form because Coordinates.Key does: arithmetic
// rounding differs on some halves, and a changed key orphans cached weather.
func round3(f float64) float64 {
	out, err := strconv.ParseFloat(strconv.FormatFloat(f, 'f', 3, 64), 64)
	if err != nil {
		return f
	}
	return out
}

const householdSelect = `
	SELECT h.id, h.name, h.created_at, s.timezone, s.digest_hour, s.latitude, s.longitude, s.updated_at
	FROM households h LEFT JOIN household_settings s ON s.household_id = h.id`

// unusableSettingsError marks a household that exists but cannot be served.
type unusableSettingsError struct {
	hh  domain.HouseholdID
	err error
}

func (e *unusableSettingsError) Error() string {
	return fmt.Sprintf("household %s: %v", e.hh, e.err)
}

func (e *unusableSettingsError) Unwrap() error { return e.err }

func scanHousehold(row speciesScanner) (domain.Household, error) {
	var (
		h          domain.Household
		id         uuid.UUID
		zone       *string
		digestHour *int
		lat, lon   *float64
		updated    *time.Time
	)
	if err := row.Scan(&id, &h.Name, &h.CreatedAt, &zone, &digestHour, &lat, &lon, &updated); err != nil {
		return domain.Household{}, err
	}
	h.ID = domain.HouseholdID(id)
	if zone == nil {
		return domain.Household{}, &unusableSettingsError{hh: h.ID, err: errors.New("no settings")}
	}
	loc, err := loadZone(*zone)
	if err != nil {
		return domain.Household{}, &unusableSettingsError{hh: h.ID, err: err}
	}
	h.Settings = domain.HouseholdSettings{Zone: loc, DigestHour: *digestHour, UpdatedAt: *updated}
	if lat != nil && lon != nil {
		h.Settings.Coordinates = &domain.Coordinates{Lat: *lat, Lon: *lon}
	}
	return h, nil
}
