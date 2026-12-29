package web

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

type apiRoom struct {
	ID         uuid.UUID         `json:"id"`
	Name       string            `json:"name"`
	Source     domain.RoomSource `json:"source"`
	TadoRoomID *string           `json:"tado_room_id"`
	Preset     *presetInput      `json:"preset" doc:"What the room is like, when its source is preset."`
	Latest     *apiReading       `json:"latest" doc:"Null when it has had no reading, as a preset room never has."`
}

type apiReading struct {
	ObservedAt  time.Time `json:"observed_at"`
	TempC       float64   `json:"temp_c"`
	HumidityPct float64   `json:"humidity_pct"`
}

func apiRoomFrom(r domain.Room) apiRoom {
	out := apiRoom{ID: r.ID, Name: r.Name, Source: r.Source, TadoRoomID: orNull(r.TadoRoomID)}
	if r.Preset != nil {
		out.Preset = &presetInput{TempC: r.Preset.TempC, HumidityPct: r.Preset.HumidityPct}
	}
	return out
}

func (s *Server) apiRooms(c *apiCall, _ nothing) (apiList[apiRoom], error) {
	var out apiList[apiRoom]
	rooms, err := s.Rooms.List(c.Context(), c.Household.ID)
	if err != nil {
		return out, fmt.Errorf("listing rooms: %w", err)
	}
	latest, err := s.Climate.LatestSamples(c.Context(), c.Household.ID)
	if err != nil {
		return out, fmt.Errorf("reading room climate: %w", err)
	}
	for _, room := range rooms {
		r := apiRoomFrom(room)
		if at, ok := latest[room.ID]; ok {
			r.Latest = &apiReading{ObservedAt: at.ObservedAt, TempC: at.TempC, HumidityPct: at.HumidityPct}
		}
		out.Items = append(out.Items, r)
	}
	return out, nil
}

func (s *Server) apiAddRoom(c *apiCall, in roomInput) (apiRoom, error) {
	room, err := s.addRoom(c.Context(), c.Household, in)
	return apiRoomFrom(room), err
}

type apiName struct {
	Name string `json:"name" doc:"Up to 100 characters."`
}

func (s *Server) apiChangeRoom(c *apiCall, in roomChange) (apiRoom, error) {
	id, err := c.uuid("id")
	if err != nil {
		return apiRoom{}, err
	}
	if _, err := s.changeRoom(c.Context(), c.Household, id, in); err != nil {
		return apiRoom{}, err
	}
	rooms, err := s.apiRooms(c, nothing{})
	if err != nil {
		return apiRoom{}, err
	}
	for _, room := range rooms.Items {
		if room.ID == id {
			return room, nil
		}
	}
	return apiRoom{}, notThere
}

func (s *Server) apiDeleteRoom(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Rooms.Delete(c.Context(), c.Household.ID, id)
}

type apiToken struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at" doc:"To within an hour."`
}

type apiNewToken struct {
	apiToken
	Token string `json:"token" doc:"What the script sends. It is never shown again."`
}

func apiTokenFrom(t store.HouseholdToken) apiToken {
	return apiToken{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt}
}

func (s *Server) apiTokens(c *apiCall, _ nothing) (apiList[apiToken], error) {
	var out apiList[apiToken]
	tokens, err := s.Tokens.List(c.Context(), c.Household.ID)
	if err != nil {
		return out, fmt.Errorf("listing household tokens: %w", err)
	}
	for _, t := range tokens {
		out.Items = append(out.Items, apiTokenFrom(t))
	}
	return out, nil
}

func (s *Server) apiAddToken(c *apiCall, in apiName) (apiNewToken, error) {
	made, token, err := s.addToken(c.Context(), c.Household, in.Name)
	return apiNewToken{apiToken: apiTokenFrom(made), Token: token}, err
}

func (s *Server) apiDeleteToken(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Tokens.Delete(c.Context(), c.Household.ID, id)
}

func (s *Server) identifyScript(c *apiCall) error {
	unknown := &refusal{Code: codeSignedOut, Message: "Send one of the household's tokens as a bearer token."}
	token, ok := strings.CutPrefix(c.Header.Get("Authorization"), "Bearer ")
	if !ok || !strings.HasPrefix(token, tokenPrefix) {
		return unknown
	}
	hh, err := s.Tokens.Household(c.Context(), hashToken(token), s.Clock.Now())
	if errors.Is(err, store.ErrNotFound) {
		return unknown
	}
	if err != nil {
		return fmt.Errorf("looking up a household token: %w", err)
	}
	c.Household.ID = hh
	return nil
}

const (
	maxReadings   = 500
	readingMaxAge = 14 * 24 * time.Hour
	// readingEvery is how finely a room's climate is kept.
	readingEvery = 5 * time.Minute
)

type readingsInput struct {
	Readings []readingInput `json:"readings" doc:"From 1 to 500."`
}

type readingInput struct {
	TempC       float64    `json:"temp_c"`
	HumidityPct float64    `json:"humidity_pct" doc:"Relative, from 0 to 100."`
	ObservedAt  *time.Time `json:"observed_at" doc:"Now, when it is null. At most 14 days ago and 5 minutes ahead. A room keeps the first reading of every 5 minutes."`
}

type apiReadingsKept struct {
	Kept   int `json:"kept" doc:"The rest were faults, or of 5 minutes that had a reading already."`
	Faults int `json:"faults" doc:"Readings no room of a home gives, which were dropped."`
}

func (s *Server) apiPostReadings(c *apiCall, in readingsInput) (apiReadingsKept, error) {
	id, err := c.uuid("id")
	if err != nil {
		return apiReadingsKept{}, err
	}
	room, err := s.Rooms.Get(c.Context(), c.Household.ID, id)
	if err != nil {
		return apiReadingsKept{}, err
	}
	switch room.Source {
	case domain.RoomPosted:
	case domain.RoomTado:
		return apiReadingsKept{}, &refusal{Code: codeConflict, Message: "That room is read from Tado."}
	default:
		return apiReadingsKept{}, &refusal{Code: codeConflict, Message: "That room has a preset, and takes no readings."}
	}
	if n := len(in.Readings); n == 0 || n > maxReadings {
		return apiReadingsKept{}, invalid("readings", fmt.Sprintf("Send from 1 to %d", maxReadings))
	}
	now := s.Clock.Now()
	errs := fieldErrors{}
	var out apiReadingsKept
	samples := make([]store.ClimateSample, 0, len(in.Readings))
	for i, r := range in.Readings {
		at := now
		if r.ObservedAt != nil {
			at = *r.ObservedAt
		}
		field := fmt.Sprintf("readings[%d].observed_at", i)
		switch {
		case at.After(now.Add(clockSkew)):
			errs.set(field, "Cannot be in the future")
		case at.Before(now.Add(-readingMaxAge)):
			errs.set(field, "Must be within the last 14 days")
		case climate.SensorFault(r.TempC, r.HumidityPct):
			out.Faults++
		default:
			samples = append(samples, store.ClimateSample{
				RoomID: room.ID, ObservedAt: at.UTC().Truncate(readingEvery), TempC: r.TempC, HumidityPct: r.HumidityPct,
			})
		}
	}
	if err := errs.refusal(); err != nil {
		return apiReadingsKept{}, err
	}
	if out.Kept, err = s.Climate.AddSamples(c.Context(), c.Household.ID, samples); err != nil {
		return apiReadingsKept{}, fmt.Errorf("storing readings: %w", err)
	}
	return out, nil
}
