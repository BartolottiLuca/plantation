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

type ClimateRepo struct {
	pool *pgxpool.Pool
}

func NewClimateRepo(pool *pgxpool.Pool) *ClimateRepo {
	return &ClimateRepo{pool: pool}
}

// AddSamples keeps the first sample a room has for an instant, and returns how
// many were new. A sample for a room hh does not have is dropped: the room may
// have been deleted while it was being read.
func (r *ClimateRepo) AddSamples(ctx context.Context, hh domain.HouseholdID, samples []ClimateSample) (int, error) {
	var added int
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		const q = `
			INSERT INTO room_climate_samples (household_id, room_id, observed_at, temp_c, humidity_pct)
			SELECT r.household_id, r.id, $3::timestamptz, $4::float8, $5::float8
			FROM rooms r WHERE r.household_id = $1 AND r.id = $2
			ON CONFLICT (room_id, observed_at) DO NOTHING`

		added = 0
		for _, s := range samples {
			tag, err := tx.Exec(ctx, q, uuid.UUID(hh), s.RoomID, s.ObservedAt, s.TempC, s.HumidityPct)
			if err != nil {
				return fmt.Errorf("adding climate samples: %w", err)
			}
			added += int(tag.RowsAffected())
		}
		return nil
	})
	return added, err
}

// DailyMeans groups samples by civil day in zone, the household's timezone.
func (r *ClimateRepo) DailyMeans(ctx context.Context, hh domain.HouseholdID, roomID uuid.UUID, zone *time.Location, from, to domain.Date) ([]ClimateDailyMean, error) {
	var out []ClimateDailyMean
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT (observed_at AT TIME ZONE $5)::date AS day,
				avg(temp_c), avg(humidity_pct)
			FROM room_climate_samples
			WHERE household_id = $1
				AND room_id = $2
				AND observed_at >= $3
				AND observed_at < $4
			GROUP BY day
			ORDER BY day`,
			uuid.UUID(hh), roomID, midnight(from, zone), midnight(to.AddDays(1), zone), zone.String())
		if err != nil {
			return fmt.Errorf("climate daily means: %w", err)
		}
		defer rows.Close()
		out = out[:0]
		for rows.Next() {
			var (
				m    ClimateDailyMean
				when time.Time
			)
			if err := rows.Scan(&when, &m.TempC, &m.HumidityPct); err != nil {
				return fmt.Errorf("climate daily means: %w", err)
			}
			m.Date = dateFromTime(when)
			out = append(out, m)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("climate daily means: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if out == nil {
		out = []ClimateDailyMean{}
	}
	return out, nil
}

func (r *ClimateRepo) LatestSample(ctx context.Context, hh domain.HouseholdID, roomID uuid.UUID) (ClimateSample, error) {
	var s ClimateSample
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `
			SELECT room_id, observed_at, temp_c, humidity_pct
			FROM room_climate_samples
			WHERE household_id = $1 AND room_id = $2
			ORDER BY observed_at DESC
			LIMIT 1`, uuid.UUID(hh), roomID).Scan(&s.RoomID, &s.ObservedAt, &s.TempC, &s.HumidityPct)
		if err != nil {
			return fmt.Errorf("latest climate sample: %w", mapNoRows(err))
		}
		return nil
	})
	return s, err
}

// LatestSamples is LatestSample for every room of hh that has one.
func (r *ClimateRepo) LatestSamples(ctx context.Context, hh domain.HouseholdID) (map[uuid.UUID]ClimateSample, error) {
	out := map[uuid.UUID]ClimateSample{}
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		// One index probe per room: DISTINCT ON would read six months of samples.
		rows, err := tx.Query(ctx, `
			SELECT s.room_id, s.observed_at, s.temp_c, s.humidity_pct
			FROM rooms r CROSS JOIN LATERAL (
				SELECT * FROM room_climate_samples c
				WHERE c.room_id = r.id AND c.household_id = r.household_id
				ORDER BY c.observed_at DESC LIMIT 1) s
			WHERE r.household_id = $1`, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("latest climate samples: %w", err)
		}
		samples, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ClimateSample, error) {
			var s ClimateSample
			err := row.Scan(&s.RoomID, &s.ObservedAt, &s.TempC, &s.HumidityPct)
			return s, err
		})
		if err != nil {
			return fmt.Errorf("latest climate samples: %w", err)
		}
		clear(out)
		for _, s := range samples {
			out[s.RoomID] = s
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
