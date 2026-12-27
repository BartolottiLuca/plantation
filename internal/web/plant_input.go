package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// plantInput is a plant as a person describes it. Its JSON is the API's.
type plantInput struct {
	Name          string          `json:"name" doc:"At most 200 bytes."`
	SpeciesID     uuid.UUID       `json:"species_id" doc:"A species this household can see, and not a retired one unless the plant is already of it."`
	Location      domain.Location `json:"location"`
	Place         string          `json:"place" doc:"Where it stands, in words. At most 200 bytes."`
	RoomID        *uuid.UUID      `json:"room_id" doc:"The room whose climate it lives in. Null when that is not known."`
	InGround      bool            `json:"in_ground" doc:"Only for an outdoor plant. One in a pot needs pot_diameter_cm."`
	PotDiameterCM *int            `json:"pot_diameter_cm" doc:"From 4 to 200. Null in the ground."`
	FExposure     float64         `json:"f_exposure" doc:"1.0 sheltered, 1.3 full sun or a windy balcony."`
	FRain         float64         `json:"f_rain" doc:"How much of the rain reaches it: 0 none, 0.6 partly sheltered, 0.9 fully open."`

	Kc               *float64              `json:"kc_override" doc:"From 0.05 to 2.5. Null, as for every override, means the species' own."`
	MAD              *float64              `json:"mad_override" doc:"From 0.05 to 1."`
	Substrate        *domain.SubstrateKind `json:"substrate_override"`
	BaseIntervalDays *int                  `json:"base_interval_days_override" doc:"From 1 to 365."`
	MinIntervalDays  *int                  `json:"min_interval_days_override" doc:"From 1 to 365."`
	MaxIntervalDays  *int                  `json:"max_interval_days_override" doc:"From 1 to 365."`
}

func inputFromPlant(p domain.Plant) plantInput {
	in := plantInput{
		Name: p.Name, SpeciesID: p.SpeciesID, Location: p.Location, Place: p.Place, RoomID: p.RoomID,
		InGround: p.InGround, FExposure: p.FExposure, FRain: p.FRain,
		Kc: p.Overrides.Kc, MAD: p.Overrides.MAD, Substrate: p.Overrides.Substrate,
		BaseIntervalDays: p.Overrides.BaseIntervalDays, MinIntervalDays: p.Overrides.MinIntervalDays,
		MaxIntervalDays: p.Overrides.MaxIntervalDays,
	}
	if !p.InGround {
		in.PotDiameterCM = &p.PotDiameterCM
	}
	return in
}

const maxPlantText = 200

var overrideLimits = map[string]struct{ lo, hi float64 }{
	"kc_override":                 {0.05, 2.5},
	"mad_override":                {0.05, 1},
	"base_interval_days_override": {1, 365},
	"min_interval_days_override":  {1, 365},
	"max_interval_days_override":  {1, 365},
}

func outsideLimits(field string) string {
	l := overrideLimits[field]
	return fmt.Sprintf("Must be between %g and %g", l.lo, l.hi)
}

// checkPlant puts in on p, and says what is wrong with it. A species or a room
// the household cannot see is unknown to it.
func (s *Server) checkPlant(ctx context.Context, hh domain.Household, in plantInput, p *domain.Plant) (fieldErrors, error) {
	errs := fieldErrors{}
	in.apply(p, errs)
	if err := s.chooseSpecies(ctx, hh, in.SpeciesID, p, errs); err != nil {
		return nil, err
	}
	if err := s.chooseRoom(ctx, hh, in.RoomID, p, errs); err != nil {
		return nil, err
	}
	return errs, nil
}

func (in plantInput) apply(p *domain.Plant, errs fieldErrors) {
	p.Name, p.Place = strings.TrimSpace(in.Name), strings.TrimSpace(in.Place)
	switch {
	case p.Name == "":
		errs.set("name", "Name is required")
	case len(p.Name) > maxPlantText:
		errs.set("name", "Name is too long")
	}
	if len(p.Place) > maxPlantText {
		errs.set("place", "Place is too long")
	}

	p.Location = in.Location
	if in.Location != domain.Indoor && in.Location != domain.Outdoor {
		errs.set("location", "Choose indoor or outdoor")
	}

	p.FExposure = in.FExposure
	if in.FExposure != 1.0 && in.FExposure != 1.3 {
		errs.set("f_exposure", "Choose a listed exposure")
	}
	p.FRain = in.FRain
	if in.FRain != 0 && in.FRain != 0.6 && in.FRain != 0.9 {
		errs.set("f_rain", "Choose a listed rain exposure")
	}

	p.InGround, p.PotDiameterCM = in.InGround, 0
	switch {
	case in.InGround && in.Location != domain.Outdoor:
		errs.set("in_ground", "In the ground is only for outdoor plants")
	case in.InGround:
	case in.PotDiameterCM == nil || *in.PotDiameterCM < 4 || *in.PotDiameterCM > 200:
		errs.set("pot_diameter_cm", "Pot diameter must be 4–200 cm")
	default:
		p.PotDiameterCM = *in.PotDiameterCM
	}

	p.Overrides = domain.Overrides{
		Kc: in.Kc, MAD: in.MAD, Substrate: in.Substrate,
		BaseIntervalDays: in.BaseIntervalDays, MinIntervalDays: in.MinIntervalDays, MaxIntervalDays: in.MaxIntervalDays,
	}
	if in.Substrate != nil && !catalogSubstrate(*in.Substrate) {
		errs.set("substrate_override", "Choose peat, cactus or coir")
	}
	within := func(field string, v float64) {
		// Written this way round so NaN, which a form can send, is refused.
		if l := overrideLimits[field]; !(v >= l.lo && v <= l.hi) {
			errs.set(field, outsideLimits(field))
		}
	}
	for field, v := range map[string]*float64{"kc_override": in.Kc, "mad_override": in.MAD} {
		if v != nil {
			within(field, *v)
		}
	}
	for field, v := range map[string]*int{
		"base_interval_days_override": in.BaseIntervalDays,
		"min_interval_days_override":  in.MinIntervalDays,
		"max_interval_days_override":  in.MaxIntervalDays,
	} {
		if v != nil {
			within(field, float64(*v))
		}
	}
}

func (s *Server) chooseSpecies(ctx context.Context, hh domain.Household, id uuid.UUID, p *domain.Plant, errs fieldErrors) error {
	if id == uuid.Nil {
		errs.set("species_id", "Species is required")
		return nil
	}
	sp, err := s.Species.Get(ctx, hh.ID, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		errs.set("species_id", "Unknown species")
	case err != nil:
		return fmt.Errorf("getting species: %w", err)
	case sp.Retired && sp.ID != p.SpeciesID:
		errs.set("species_id", "That species is retired")
	default:
		p.SpeciesID = sp.ID
	}
	return nil
}

func (s *Server) chooseRoom(ctx context.Context, hh domain.Household, id *uuid.UUID, p *domain.Plant, errs fieldErrors) error {
	if id == nil {
		p.RoomID = nil
		return nil
	}
	room, err := s.Rooms.Get(ctx, hh.ID, *id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		errs.set("room_id", "Unknown room")
	case err != nil:
		return fmt.Errorf("getting room: %w", err)
	default:
		p.RoomID = &room.ID
	}
	return nil
}

// No watering interval exceeds 365 days, so an older date schedules the same; the bound catches a mistyped year.
const lastWateredMaxAgeDays = 365

// wateredOn returns nil for no date or today: the schedule already starts on the
// day the plant is added.
func wateredOn(d *domain.Date, now time.Time, loc *time.Location, errs fieldErrors) *time.Time {
	today := domain.TodayIn(now, loc)
	switch {
	case d == nil:
		return nil
	case today.Before(*d):
		errs.set("last_watered", "Last watered cannot be in the future")
		return nil
	case d.Before(today.AddDays(-lastWateredMaxAgeDays)):
		errs.set("last_watered", "Last watered must be within the last year")
		return nil
	case *d == today:
		return nil
	}
	// Noon keeps the civil date intact in any zone within 11 hours of loc.
	at := time.Date(d.Year, d.Month, d.Day, 12, 0, 0, 0, loc)
	return &at
}

// createPlant stores a plant that has been checked, and when it was last watered
// if that is known.
func (s *Server) createPlant(ctx context.Context, hh domain.Household, p domain.Plant, watered *time.Time, source string) (domain.Plant, error) {
	created, err := s.Plants.Create(ctx, hh.ID, p)
	if err != nil {
		return domain.Plant{}, fmt.Errorf("creating plant: %w", err)
	}
	if watered != nil {
		slug := domain.WaterSlug
		if _, err := s.Events.Add(ctx, hh.ID, domain.CareEvent{
			PlantID: created.ID, Kind: domain.Water, TaskSlug: &slug, DoneAt: *watered, Source: source,
		}); err != nil {
			return domain.Plant{}, fmt.Errorf("logging last watering: %w", err)
		}
	}
	return created, nil
}

// taskInput is the household's say over one of a plant's tasks.
type taskInput struct {
	Enabled      bool         `json:"enabled"`
	IntervalDays *int         `json:"interval_days" doc:"From 1 to 3650, or null for the species' own. Watering has none, because the water balance decides, and ignores it."`
	SnoozeUntil  *domain.Date `json:"snooze_until" doc:"Not due before this day."`
}

func (in taskInput) control(plant uuid.UUID, slug string, kind domain.TaskKind) (store.CareTask, fieldErrors) {
	errs := fieldErrors{}
	t := store.CareTask{PlantID: plant, TaskSlug: slug, Enabled: in.Enabled, SnoozedUntil: in.SnoozeUntil}
	if n := in.IntervalDays; n != nil {
		if *n < 1 || *n > 3650 {
			errs.set("interval_days", badTaskInterval)
		}
		// Water is scheduled from the reservoir model, not an interval; the
		// plant-level base_interval_days_override is its knob (SPEC §7.7).
		if kind != domain.Water {
			t.IntervalDaysOverride = n
		}
	}
	return t, errs
}

const badTaskInterval = "interval_days must be a whole number of days from 1 to 3650"
