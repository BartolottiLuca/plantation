package domain

import (
	"time"

	"github.com/google/uuid"
)

// RoomSource says where a room's readings come from (SPEC §20).
type RoomSource string

const (
	RoomPreset RoomSource = "preset"
	RoomTado   RoomSource = "tado"
	RoomPosted RoomSource = "posted"
)

// Room is a place in a household whose temperature and humidity are known.
type Room struct {
	ID     uuid.UUID
	Name   string // unique within the household
	Source RoomSource
	// TadoRoomID is Tado's own id for the room, set only when Source is RoomTado.
	TadoRoomID string
	Preset     *Preset // set only when Source is RoomPreset
	CreatedAt  time.Time
}

// Preset is what a person says a room is like, when nothing measures it.
type Preset struct {
	TempC, HumidityPct float64
}
