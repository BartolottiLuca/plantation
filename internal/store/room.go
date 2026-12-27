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
		got, err := scanRoom(tx.QueryRow(ctx, `
			INSERT INTO rooms AS r (household_id, name, source, tado_room_id) VALUES ($1, $2, $3, NULLIF($4, ''))
			RETURNING `+roomColumns, uuid.UUID(hh), room.Name, string(room.Source), room.TadoRoomID))
		if err != nil {
			return fmt.Errorf("creating room: %w", mapUnique(err))
		}
		out = got
		return nil
	})
	return out, err
}

// Rename is ErrConflict when hh has another room of that name.
func (r *RoomRepo) Rename(ctx context.Context, hh domain.HouseholdID, id uuid.UUID, name string) (domain.Room, error) {
	var out domain.Room
	err := asHousehold(ctx, r.pool, hh, func(tx pgx.Tx) error {
		got, err := scanRoom(tx.QueryRow(ctx, `
			UPDATE rooms r SET name = $3 WHERE r.id = $1 AND r.household_id = $2
			RETURNING `+roomColumns, id, uuid.UUID(hh), name))
		if err != nil {
			return fmt.Errorf("renaming room: %w", mapUnique(mapNoRows(err)))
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

const roomColumns = `r.id, r.name, r.source, COALESCE(r.tado_room_id, ''), r.created_at`

func scanRoom(row speciesScanner) (domain.Room, error) {
	var out domain.Room
	var source string
	err := row.Scan(&out.ID, &out.Name, &source, &out.TadoRoomID, &out.CreatedAt)
	out.Source = domain.RoomSource(source)
	return out, err
}
