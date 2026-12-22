package domain

import (
	"fmt"
	"time"
)

type Household struct {
	ID        HouseholdID
	Name      string
	CreatedAt time.Time
	Settings  HouseholdSettings
}

// HouseholdSettings is what a household decides for itself (SPEC §18). The
// Discord webhook is not here: it is a secret, and this struct travels
// everywhere.
type HouseholdSettings struct {
	// Zone is never nil on a household read from the store. Zone.String() is
	// the IANA name that is stored.
	Zone       *time.Location
	DigestHour int
	// Coordinates is nil when the household gave no location: it has no weather.
	Coordinates *Coordinates
	UpdatedAt   time.Time
}

// Coordinates are where a household's outdoor plants stand. Never log them, in
// any precision: Key names a home to about 110 m.
type Coordinates struct {
	Lat, Lon float64
}

// Key is the location_key weather is cached under.
func (c Coordinates) Key() string {
	return fmt.Sprintf("%.3f,%.3f", c.Lat, c.Lon)
}
