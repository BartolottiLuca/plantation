package store

import (
	"context"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxRooms = 50

// RoomRepo is a household's rooms (SPEC §20).
type RoomRepo struct {
	pool *pgxpool.Pool
}

func NewRoomRepo(pool *pgxpool.Pool) *RoomRepo {
	return &RoomRepo{pool: pool}
}

func (r *RoomRepo) List(ctx context.Context, hh domain.HouseholdID) ([]domain.Room, error) {
	return r.list(ctx, hh, `ORDER BY lower(r.name), r.id`)
}

// TadoInUse is the rooms the scheduler samples: those fed by Tado that have an
// active plant.
func (r *RoomRepo) TadoInUse(ctx context.Context, hh domain.HouseholdID) ([]domain.Room, error) {
	return r.list(ctx, hh, `
		AND r.source = 'tado'
		AND EXISTS (SELECT 1 FROM plants p WHERE p.room_id = r.id AND p.household_id = r.household_id AND p.active)
		ORDER BY r.id`)
}

func (r *RoomRepo) list(ctx context.Context, hh domain.HouseholdID, rest string) ([]domain.Room, error) {
	var out []domain.Room
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT `+roomColumns+` FROM rooms r WHERE r.household_id = $1 `+rest, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("listing rooms: %w", err)
		}
		out, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (domain.Room, error) { return scanRoom(row) })
		if err != nil {
			return fmt.Errorf("listing rooms: %w", err)
		}
		return nil
	})
	return out, err
}

func (r *RoomRepo) Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Room, error) {
	var out domain.Room
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		got, err := scanRoom(tx.QueryRow(ctx, `SELECT `+roomColumns+` FROM rooms r WHERE r.id = $1 AND r.household_id = $2`,
			id, uuid.UUID(hh)))
		if err != nil {
			return fmt.Errorf("getting room: %w", mapNoRows(err))
		}
		out = got
		return nil
	})
	return out, err
}

// Create is ErrConflict when hh already has a room of that name or for that Tado
// room, and ErrTooMany when it has as many rooms as it may.
func (r *RoomRepo) Create(ctx context.Context, hh domain.HouseholdID, room domain.Room) (domain.Room, error) {
	var out domain.Room
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		if err := lockHousehold(ctx, tx, hh); err != nil {
			return err
		}
		var have int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM rooms WHERE household_id = $1`, uuid.UUID(hh)).Scan(&have); err != nil {
			return fmt.Errorf("creating room: %w", err)
		}
		if have >= maxRooms {
			return ErrTooMany
		}
		temp, humidity := presetColumns(room.Preset)
		got, err := scanRoom(tx.QueryRow(ctx, `
			INSERT INTO rooms AS r (household_id, name, source, tado_room_id, preset_temp_c, preset_humidity_pct)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6)
			RETURNING `+roomColumns, uuid.UUID(hh), room.Name, string(room.Source), room.TadoRoomID, temp, humidity))
		if err != nil {
			return fmt.Errorf("creating room: %w", mapUnique(err))
		}
		out = got
		return nil
	})
	return out, err
}

// Update writes the room's name and preset; its source is for good. It is
// ErrConflict when hh has another room of that name.
func (r *RoomRepo) Update(ctx context.Context, hh domain.HouseholdID, room domain.Room) (domain.Room, error) {
	var out domain.Room
	temp, humidity := presetColumns(room.Preset)
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		got, err := scanRoom(tx.QueryRow(ctx, `
			UPDATE rooms r SET name = $3, preset_temp_c = $4, preset_humidity_pct = $5
			WHERE r.id = $1 AND r.household_id = $2
			RETURNING `+roomColumns, room.ID, uuid.UUID(hh), room.Name, temp, humidity))
		if err != nil {
			return fmt.Errorf("updating room: %w", mapUnique(mapNoRows(err)))
		}
		out = got
		return nil
	})
	return out, err
}

// Delete takes the room's samples with it and leaves its plants without a room.
func (r *RoomRepo) Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	return asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM rooms WHERE id = $1 AND household_id = $2`, id, uuid.UUID(hh))
		if err != nil {
			return fmt.Errorf("deleting room: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return nil
	})
}

const roomColumns = `r.id, r.name, r.source, COALESCE(r.tado_room_id, ''), r.preset_temp_c, r.preset_humidity_pct, r.created_at`

func presetColumns(p *domain.Preset) (temp, humidity *float64) {
	if p == nil {
		return nil, nil
	}
	return &p.TempC, &p.HumidityPct
}

func scanRoom(row speciesScanner) (domain.Room, error) {
	var out domain.Room
	var source string
	var temp, humidity *float64
	err := row.Scan(&out.ID, &out.Name, &source, &out.TadoRoomID, &temp, &humidity, &out.CreatedAt)
	out.Source = domain.RoomSource(source)
	if temp != nil && humidity != nil {
		out.Preset = &domain.Preset{TempC: *temp, HumidityPct: *humidity}
	}
	return out, err
}
