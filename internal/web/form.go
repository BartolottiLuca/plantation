package web

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

type plantForm struct {
	Name          string
	SpeciesID     string
	Location      string
	Place         string
	RoomID        string
	Container     string
	PotDiameterCM string
	FExposure     string
	FRain         string
	Kc            string
	MAD           string
	Substrate     string
	BaseInterval  string
	MinInterval   string
	MaxInterval   string
	LastWatered   string
	Errors        fieldErrors
}

func blankForm(today domain.Date) plantForm {
	return plantForm{
		Location:      string(domain.Indoor),
		Container:     "pot",
		FExposure:     "1.0",
		FRain:         "0.0",
		PotDiameterCM: "18",
		LastWatered:   today.String(),
		Errors:        fieldErrors{},
	}
}

func formFromPlant(p domain.Plant) plantForm {
	f := plantForm{
		Name:          p.Name,
		SpeciesID:     p.SpeciesID.String(),
		Location:      string(p.Location),
		Place:         p.Place,
		Container:     "pot",
		PotDiameterCM: strconv.Itoa(p.PotDiameterCM),
		FExposure:     fmt.Sprintf("%.1f", p.FExposure),
		FRain:         fmt.Sprintf("%.1f", p.FRain),
		Errors:        fieldErrors{},
	}
	if p.InGround {
		f.Container = "ground"
		f.PotDiameterCM = ""
	}
	if p.RoomID != nil {
		f.RoomID = p.RoomID.String()
	}
	o := p.Overrides
	if o.Kc != nil {
		f.Kc = strconv.FormatFloat(*o.Kc, 'f', -1, 64)
	}
	if o.MAD != nil {
		f.MAD = strconv.FormatFloat(*o.MAD, 'f', -1, 64)
	}
	if o.Substrate != nil {
		f.Substrate = string(*o.Substrate)
	}
	if o.BaseIntervalDays != nil {
		f.BaseInterval = strconv.Itoa(*o.BaseIntervalDays)
	}
	if o.MinIntervalDays != nil {
		f.MinInterval = strconv.Itoa(*o.MinIntervalDays)
	}
	if o.MaxIntervalDays != nil {
		f.MaxInterval = strconv.Itoa(*o.MaxIntervalDays)
	}
	return f
}

func parsePlantForm(r *http.Request) plantForm {
	return plantForm{
		Name:          strings.TrimSpace(r.FormValue("name")),
		SpeciesID:     strings.TrimSpace(r.FormValue("species_id")),
		Location:      strings.TrimSpace(r.FormValue("location")),
		Place:         strings.TrimSpace(r.FormValue("place")),
		RoomID:        strings.TrimSpace(r.FormValue("room_id")),
		Container:     strings.TrimSpace(r.FormValue("container")),
		PotDiameterCM: strings.TrimSpace(r.FormValue("pot_diameter_cm")),
		FExposure:     strings.TrimSpace(r.FormValue("f_exposure")),
		FRain:         strings.TrimSpace(r.FormValue("f_rain")),
		Kc:            strings.TrimSpace(r.FormValue("kc_override")),
		MAD:           strings.TrimSpace(r.FormValue("mad_override")),
		Substrate:     strings.TrimSpace(r.FormValue("substrate_override")),
		BaseInterval:  strings.TrimSpace(r.FormValue("base_interval_days_override")),
		MinInterval:   strings.TrimSpace(r.FormValue("min_interval_days_override")),
		MaxInterval:   strings.TrimSpace(r.FormValue("max_interval_days_override")),
		LastWatered:   strings.TrimSpace(r.FormValue("last_watered")),
		Errors:        fieldErrors{},
	}
}

// lastWatered is nil when there is nothing to log.
func (f *plantForm) lastWatered(now time.Time, loc *time.Location) *time.Time {
	if f.LastWatered == "" {
		return nil
	}
	d, err := domain.ParseDate(f.LastWatered)
	if err != nil {
		f.Errors.set("last_watered", "Enter a date as YYYY-MM-DD")
		return nil
	}
	return wateredOn(&d, now, loc, f.Errors)
}

// input reads what was typed. What it cannot read it says here, and leaves at a
// value that plantInput.apply refuses with the same words.
func (f *plantForm) input() plantInput {
	in := plantInput{
		Name: f.Name, Place: f.Place, Location: domain.Location(f.Location),
		FExposure: choice(f.FExposure), FRain: choice(f.FRain),
		Kc:               number(f.Kc, "kc_override", f.Errors),
		MAD:              number(f.MAD, "mad_override", f.Errors),
		BaseIntervalDays: whole(f.BaseInterval, "base_interval_days_override", f.Errors),
		MinIntervalDays:  whole(f.MinInterval, "min_interval_days_override", f.Errors),
		MaxIntervalDays:  whole(f.MaxInterval, "max_interval_days_override", f.Errors),
	}
	if f.SpeciesID != "" {
		id, err := uuid.Parse(f.SpeciesID)
		if err != nil {
			f.Errors.set("species_id", "Unknown species")
		}
		in.SpeciesID = id
	}
	if f.RoomID != "" {
		id, err := uuid.Parse(f.RoomID)
		if err != nil {
			f.Errors.set("room_id", "Unknown room")
		}
		in.RoomID = &id
	}
	switch f.Container {
	case "", "pot":
		if n, err := strconv.Atoi(f.PotDiameterCM); err == nil {
			in.PotDiameterCM = &n
		}
	case "ground":
		in.InGround = true
	default:
		f.Errors.set("container", "Choose a pot or in the ground")
	}
	if f.Substrate != "" {
		kind := domain.SubstrateKind(f.Substrate)
		in.Substrate = &kind
	}
	return in
}

// refuse adds what checkPlant found. The form asks about the ground and the pot
// as one question.
func (f *plantForm) refuse(errs fieldErrors) {
	if msg, ok := errs["in_ground"]; ok {
		delete(errs, "in_ground")
		errs["container"] = msg
	}
	f.Errors.merge(errs)
}

// choice is a value no choice has when s is not a number.
func choice(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return -1
	}
	return v
}

func number(s, field string, errs fieldErrors) *float64 {
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		errs.set(field, outsideLimits(field))
		return nil
	}
	return &v
}

func whole(s, field string, errs fieldErrors) *int {
	if s == "" {
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		errs.set(field, outsideLimits(field))
		return nil
	}
	return &n
}

func (f plantForm) ok() bool {
	return len(f.Errors) == 0
}

func (f plantForm) advancedOpen() bool {
	if f.Kc != "" || f.MAD != "" || f.Substrate != "" || f.BaseInterval != "" || f.MinInterval != "" || f.MaxInterval != "" {
		return true
	}
	for _, k := range []string{"kc_override", "mad_override", "substrate_override", "base_interval_days_override", "min_interval_days_override", "max_interval_days_override"} {
		if f.Errors[k] != "" {
			return true
		}
	}
	return false
}

func (s *Server) pickerSpecies(ctx context.Context, hh domain.Household, keep string) ([]domain.Species, error) {
	all, err := s.Species.List(ctx, hh.ID)
	if err != nil {
		return nil, fmt.Errorf("listing species: %w", err)
	}
	out := make([]domain.Species, 0, len(all))
	for _, sp := range all {
		if !sp.Retired || sp.ID.String() == keep {
			out = append(out, sp)
		}
	}
	return out, nil
}
