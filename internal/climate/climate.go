// Package climate reads indoor temperature and humidity (Tado X).
package climate

import (
	"context"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

const (
	StateUnlinked    = "unlinked"
	StateLinked      = "linked"
	StateNeedsReauth = "needs_reauth"
)

type RoomClimate struct {
	RoomID      string
	Name        string
	TempC       float64
	HumidityPct float64
	ObservedAt  time.Time
}

// SensorFault reports a reading no room of a home gives: the sensor is broken or
// reading something else (SPEC §7.3).
func SensorFault(tempC, humidityPct float64) bool {
	return !(tempC >= 0 && tempC <= 45 && humidityPct >= 10 && humidityPct <= 95)
}

type LinkStatus struct {
	State             string
	HomeID            string
	AccessExpiresAt   time.Time
	RefreshObtainedAt time.Time
}

type IndoorClimateProvider interface {
	// Rooms returns one current reading per room of the household's linked home,
	// or an empty slice when unavailable.
	Rooms(ctx context.Context, hh domain.HouseholdID) ([]RoomClimate, error)
	// Status reports the household's link state for the diagnostics page; never
	// returns an error.
	Status(ctx context.Context, hh domain.HouseholdID) LinkStatus
}

type NoopClimate struct{}

func (*NoopClimate) Rooms(context.Context, domain.HouseholdID) ([]RoomClimate, error) {
	return []RoomClimate{}, nil
}

func (*NoopClimate) Status(context.Context, domain.HouseholdID) LinkStatus {
	return LinkStatus{State: StateUnlinked}
}

var _ IndoorClimateProvider = (*NoopClimate)(nil)
