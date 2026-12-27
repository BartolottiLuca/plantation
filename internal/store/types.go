package store

import (
	"context"
	"errors"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

var (
	ErrNotFound = errors.New("store: not found")
	// ErrConflict means a create collided with an existing row's unique key.
	ErrConflict = errors.New("store: already exists")
	// ErrInvalidTimezone means Go or Postgres does not know the name. Both
	// compute dates with it (SPEC §18).
	ErrInvalidTimezone = errors.New("store: unknown timezone")
	// ErrLastMember means a household would be left with nobody in it.
	ErrLastMember = errors.New("store: the last member cannot leave")
	// ErrTooMany means a household already has as many of something as it may.
	ErrTooMany = errors.New("store: too many")
)

const (
	WeatherObserved = "observed"
	WeatherForecast = "forecast"

	TadoUnlinked    = "unlinked"
	TadoLinked      = "linked"
	TadoNeedsReauth = "needs_reauth"

	NotificationClaimed = "claimed"
	NotificationSent    = "sent"
	NotificationSkipped = "skipped"
	NotificationFailed  = "failed"
)

// CareTask is a per-plant enable/snooze row, keyed on the species task's slug
// rather than its kind — a species may have two tasks of one kind (lavender's
// two prunings), and each needs its own row. It is not a domain type.
type CareTask struct {
	ID                   int64
	PlantID              uuid.UUID
	TaskSlug             string
	Enabled              bool
	IntervalDaysOverride *int
	SnoozedUntil         *domain.Date
}

// PlantWithSpecies is a plant list row with its catalog species joined.
type PlantWithSpecies struct {
	Plant   domain.Plant
	Species domain.Species
}

// WeatherDay is the store-local weather cache row. Dates are civil domain.Date.
// Do not import internal/weather from this package.
type WeatherDay struct {
	LocationKey string
	Date        domain.Date
	Kind        string
	ET0MM       *float64
	PrecipMM    *float64
	PrecipProb  *float64
	TMinC       *float64
	TMaxC       *float64
	FetchedAt   time.Time
}

// ClimateSample is one reading of a room. Do not import internal/climate.
type ClimateSample struct {
	RoomID      uuid.UUID
	ObservedAt  time.Time
	TempC       float64
	HumidityPct float64
}

// HouseholdToken lets a script post readings for one household (SPEC §20). The
// token itself is never stored, only its hash.
type HouseholdToken struct {
	ID         uuid.UUID
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// ClimateDailyMean is the per-day average of ClimateSample rows.
type ClimateDailyMean struct {
	Date        domain.Date
	TempC       float64
	HumidityPct float64
}

// TadoToken is one household's token record. Callers must never log token fields.
type TadoToken struct {
	AccessToken          *string
	AccessExpiresAt      *time.Time
	RefreshToken         *string
	PreviousRefreshToken *string
	RefreshObtainedAt    *time.Time
	HomeID               *string
	State                string
	UpdatedAt            time.Time
}

// TadoTokenWriter persists the locked tado_token row. There is no unlocked Save.
type TadoTokenWriter interface {
	Write(ctx context.Context, tok TadoToken) error
}

// Notification is one outbox row.
type Notification struct {
	ID          int64
	HouseholdID domain.HouseholdID
	DedupeKey   string
	Kind        string
	Status      string
	ClaimedAt   time.Time
	SentAt      *time.Time
	Attempts    int
	Body        string
	LastError   string
}

// Session is a signed-in browser. Its token is never stored, only its hash.
type Session struct {
	User domain.User
	// HouseholdID is the household the user is working in; nil when they belong
	// to none.
	HouseholdID *domain.HouseholdID
	LastSeenAt  time.Time
}

// Membership is one of a user's households.
type Membership struct {
	HouseholdID domain.HouseholdID
	Name        string
	InUse       bool
}

// Member is one of a household's people.
type Member struct {
	User     domain.User
	JoinedAt time.Time
}

// Invitation asks whoever can prove Email to join a household. It holds no
// secret (SPEC §19).
type Invitation struct {
	ID            uuid.UUID
	Email         string
	HouseholdName string
	InvitedBy     string // the member's address
	ExpiresAt     time.Time
}
