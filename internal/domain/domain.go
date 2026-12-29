// Package domain holds the shared nouns. A type is declared here once and
// imported everywhere else. This package may import only the standard library
// and github.com/google/uuid.
package domain

import (
	"time"

	"github.com/google/uuid"
)

// HouseholdID is its own type so a plant id cannot be passed where a household
// is meant: scope (SPEC §17) is checked by the compiler at every call site.
type HouseholdID uuid.UUID

func (h HouseholdID) String() string {
	return uuid.UUID(h).String()
}

// DefaultHouseholdID is the household migration 0006 creates and gives every
// existing row to. While sign-in is off, every request acts as it (SPEC §17).
var DefaultHouseholdID = HouseholdID(uuid.MustParse("00000000-0000-0000-0000-000000000001"))

type Location string

const (
	Indoor  Location = "indoor"
	Outdoor Location = "outdoor"
)

// TaskKind is the curated care vocabulary. It is closed on purpose: the digest
// groups by it and the care history is queried by it, so a typo must not become
// a new kind of care. Widening it is a SPEC §3 amendment.
//
// `inspect` is log-only — it can be recorded and appears in the history, but no
// species task drives it. There is no defensible interval for "have a look".
type TaskKind string

const (
	Water     TaskKind = "water"
	Prune     TaskKind = "prune"
	Pinch     TaskKind = "pinch"
	Deadhead  TaskKind = "deadhead"
	Fertilize TaskKind = "fertilize"
	TopDress  TaskKind = "top_dress"
	Repot     TaskKind = "repot"
	Divide    TaskKind = "divide"
	Harvest   TaskKind = "harvest"
	Mulch     TaskKind = "mulch"
	Stake     TaskKind = "stake"
	Inspect   TaskKind = "inspect"
)

// WaterSlug is reserved. Watering is scheduled from the reservoir model and is
// per-plant, so it never appears in Species.Tasks — but reserving the slug lets
// every task, watering included, be addressed the same way in the URL space.
const WaterSlug = "water"

// TaskKinds returns the vocabulary in display order. Callers that validate or
// render a kind read it from here rather than keeping a second list.
func TaskKinds() []TaskKind {
	return []TaskKind{
		Water, Prune, Pinch, Deadhead, Fertilize, TopDress,
		Repot, Divide, Harvest, Mulch, Stake, Inspect,
	}
}

// Valid reports whether k is in the vocabulary.
func (k TaskKind) Valid() bool {
	for _, known := range TaskKinds() {
		if k == known {
			return true
		}
	}
	return false
}

type SubstrateKind string

const (
	Peat   SubstrateKind = "peat"
	Cactus SubstrateKind = "cactus"
	Coir   SubstrateKind = "coir"
)

// SpeciesOrigin records who wrote a species record's numbers, so a row a year
// old can still say whether a person or a model chose its constants.
type SpeciesOrigin string

const (
	OriginAI     SpeciesOrigin = "ai"     // drafted by a model, then reviewed and saved by the user
	OriginManual SpeciesOrigin = "manual" // typed in by the user
	OriginSeed   SpeciesOrigin = "seed"   // came with the app
)

type Species struct {
	// ID is what a plant references and a URL names.
	ID uuid.UUID
	// HouseholdID is nil for a species in the shared catalog, which only the
	// operator changes; otherwise the species is private to that household.
	HouseholdID *HouseholdID
	// Slug is unique within its scope: the shared catalog, or one household.
	Slug             string
	CommonName       string
	ScientificName   string
	Description      string // a paragraph on the plant; CareAdvice stays the short practical note
	Kc               float64
	Substrate        SubstrateKind
	MAD              float64
	BaseIntervalDays int
	MinIntervalDays  int
	MaxIntervalDays  int
	// DormantMonths and DormancyFactor are the species' rest period as it shows
	// indoors. They apply only to a plant kept indoors: outdoors, winter dormancy
	// already arrives through low ET0 (SPEC §7.2).
	DormantMonths  []time.Month
	DormancyFactor float64
	MinTempC       float64
	FrostTender    bool
	// Tasks is every fixed-interval task this species needs, in display order.
	// Watering is absent by design: it is computed, not declared.
	Tasks      []SpeciesTask
	CareAdvice string
	Retired    bool

	Origin SpeciesOrigin
	// AIModel and AIDraftedAt are set only when Origin is OriginAI.
	AIModel     string
	AIDraftedAt *time.Time
}

// SpeciesTask is one declared unit of care. A species may hold several of the
// same Kind — lavender wants a hard prune in spring and a light trim after
// flowering — which is why tasks carry a Slug rather than being keyed by Kind.
//
// Slug is a permanent identity within the species: renaming it orphans every
// care event that references it.
// It is unique per species, not globally, so two species may both have `feed`.
type SpeciesTask struct {
	Slug         string
	Kind         TaskKind
	Label        string // what the UI and the digest call it
	IntervalDays int
	ActiveMonths []time.Month // empty means all year
	// OnlyIn restricts the task to plants kept in one place — mulching a bed is
	// outdoor care. Empty means the task applies wherever the plant is.
	OnlyIn Location
}

type Plant struct {
	ID        uuid.UUID
	Name      string
	SpeciesID uuid.UUID
	Location  Location
	Place     string
	RoomID    *uuid.UUID // one of the household's rooms; nil when its climate is unknown
	InGround  bool
	// PotDiameterCM is centimeters, what a person measures with a tape and reads
	// off a label; 0 when InGround. care.Effective converts to millimeters for
	// the reservoir model, which works in the same unit as ET0 and rainfall.
	PotDiameterCM int
	FExposure     float64
	FRain         float64
	AcquiredAt    *time.Time
	Active        bool
	Notes         string
	Overrides     Overrides
}

// Overrides are nullable mirrors of the species tunables. The effective value
// is always COALESCE(override, species), resolved by care.Effective.
type Overrides struct {
	Kc               *float64
	MAD              *float64
	Substrate        *SubstrateKind
	BaseIntervalDays *int
	MinIntervalDays  *int
	MaxIntervalDays  *int
}

type CareEvent struct {
	ID int64
	// UID is what the API calls the event. The client that logs it chooses it, so
	// that sending it twice logs it once (SPEC §21). Unique within its plant.
	UID     uuid.UUID
	PlantID uuid.UUID
	Kind    TaskKind
	// TaskSlug names the species task this event satisfies. It is nil on every
	// row logged before tasks had identity: backfilling would mean guessing, and
	// for a species with two tasks of one kind the guess is undecidable. The
	// engine treats a nil slug as satisfying any task of the event's Kind.
	TaskSlug *string
	DoneAt   time.Time
	Note     string
	Source   string
	VoidedAt *time.Time
}
