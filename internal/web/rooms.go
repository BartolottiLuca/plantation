package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const (
	roomListTimeout = 3 * time.Second
	maxRoomName     = 100
	maxTadoRoomID   = 100
)

// roomInput is a room somebody adds.
type roomInput struct {
	Name       string            `json:"name" doc:"Up to 100 characters, and no other room of the household has it."`
	Source     domain.RoomSource `json:"source" doc:"preset is what you say it is like; tado is read from the linked Tado home; posted takes readings from a script. It cannot be changed later."`
	TadoRoomID *string           `json:"tado_room_id" doc:"Which of the Tado home's rooms this is, when source is tado."`
	Preset     *presetInput      `json:"preset" doc:"What the room is usually like, when source is preset."`
}

type roomChange struct {
	Name   string       `json:"name" doc:"Up to 100 characters, and no other room of the household has it."`
	Preset *presetInput `json:"preset" doc:"What the room is usually like, when its source is preset. Changing it moves the schedule of the plants in it."`
}

type presetInput struct {
	TempC       float64 `json:"temp_c" doc:"From 0 to 45."`
	HumidityPct float64 `json:"humidity_pct" doc:"Relative, from 10 to 95."`
}

func (in *presetInput) check(source domain.RoomSource, errs fieldErrors) *domain.Preset {
	switch {
	case source != domain.RoomPreset && in != nil:
		errs.set("preset", "Only for a room that nothing measures")
	case source != domain.RoomPreset:
	case in == nil:
		errs.set("preset", "Say what the room is like")
	case climate.SensorFault(in.TempC, in.HumidityPct):
		errs.set("preset", "A room is from 0 to 45 °C, with from 10 to 95 % humidity")
	default:
		return &domain.Preset{TempC: in.TempC, HumidityPct: in.HumidityPct}
	}
	return nil
}

func checkName(name string, limit int, errs fieldErrors) string {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n == 0 || n > limit {
		errs.set("name", fmt.Sprintf("Give it a name of up to %d characters", limit))
	}
	return name
}

func (s *Server) addRoom(ctx context.Context, hh domain.Household, in roomInput) (domain.Room, error) {
	errs := fieldErrors{}
	room := domain.Room{Name: checkName(in.Name, maxRoomName, errs), Source: in.Source}
	if in.TadoRoomID != nil {
		room.TadoRoomID = strings.TrimSpace(*in.TadoRoomID)
	}
	room.Preset = in.Preset.check(in.Source, errs)
	switch in.Source {
	case domain.RoomTado:
		if n := len(room.TadoRoomID); n == 0 || n > maxTadoRoomID {
			errs.set("tado_room_id", "Say which of Tado's rooms this is")
		}
	case domain.RoomPreset, domain.RoomPosted:
		if room.TadoRoomID != "" {
			errs.set("tado_room_id", "Only for a room read from Tado")
		}
	default:
		errs.set("source", "Choose preset, tado or posted")
	}
	if err := errs.refusal(); err != nil {
		return domain.Room{}, err
	}
	room, err := s.Rooms.Create(ctx, hh.ID, room)
	switch {
	case errors.Is(err, store.ErrConflict):
		return domain.Room{}, &refusal{Code: codeConflict, Message: "There is already a room with that name, or for that Tado room."}
	case errors.Is(err, store.ErrTooMany):
		return domain.Room{}, &refusal{Code: codeConflict, Message: "There are as many rooms as a household can have."}
	}
	return room, err
}

func (s *Server) changeRoom(ctx context.Context, hh domain.Household, id uuid.UUID, in roomChange) (domain.Room, error) {
	room, err := s.Rooms.Get(ctx, hh.ID, id)
	if err != nil {
		return domain.Room{}, err
	}
	errs := fieldErrors{}
	room.Name = checkName(in.Name, maxRoomName, errs)
	room.Preset = in.Preset.check(room.Source, errs)
	if err := errs.refusal(); err != nil {
		return domain.Room{}, err
	}
	room, err = s.Rooms.Update(ctx, hh.ID, room)
	if errors.Is(err, store.ErrConflict) {
		return domain.Room{}, &refusal{Code: codeConflict, Message: "There is already a room with that name."}
	}
	return room, err
}

const (
	maxTokenName = 100
	// tokenPrefix lets somebody who finds a token, and a scanner looking for
	// leaked ones, tell what it is.
	tokenPrefix = "sgh_"
)

// addToken returns the token itself, which is stored nowhere.
func (s *Server) addToken(ctx context.Context, hh domain.Household, name string) (store.HouseholdToken, string, error) {
	errs := fieldErrors{}
	name = checkName(name, maxTokenName, errs)
	if err := errs.refusal(); err != nil {
		return store.HouseholdToken{}, "", err
	}
	var b [32]byte
	_, _ = rand.Read(b[:]) // never fails
	token := tokenPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	made, err := s.Tokens.Create(ctx, hh.ID, name, hashToken(token))
	if errors.Is(err, store.ErrTooMany) {
		return store.HouseholdToken{}, "", &refusal{Code: codeConflict, Message: "There are as many tokens as a household can have. Delete one first."}
	}
	return made, token, err
}

func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// tadoRooms is empty when Tado is off, unlinked or not answering.
func (s *Server) tadoRooms(ctx context.Context, hh domain.Household) []climate.RoomClimate {
	if s.TadoRooms == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, roomListTimeout)
	defer cancel()
	rooms, err := s.TadoRooms.Rooms(ctx, hh.ID)
	if err != nil {
		slog.Error("listing tado rooms", "household_id", hh.ID.String(), "err", err)
		return nil
	}
	return rooms
}

func (s *Server) registerRooms(mux Mux) {
	mux.HandleFunc("GET /settings/rooms", s.read(s.roomsGET))
	mux.HandleFunc("POST /settings/rooms", s.write(s.addRoomPOST))
	mux.HandleFunc("POST /settings/rooms/{id}", s.write(s.changeRoomPOST))
	mux.HandleFunc("POST /settings/rooms/{id}/delete", s.write(s.deleteRoomPOST))
	mux.HandleFunc("POST /settings/rooms/tokens", s.write(s.addTokenPOST))
	mux.HandleFunc("POST /settings/rooms/tokens/{id}/delete", s.write(s.deleteTokenPOST))
}

type roomView struct {
	ID      uuid.UUID
	Name    string
	Posted  bool
	Preset  *domain.Preset
	InTado  string // what Tado calls it, when that is known and is another name
	Reading string
	URL     string // where a script posts to
}

type tokenView struct {
	ID       uuid.UUID
	Name     string
	Since    string
	LastUsed string
}

type roomsData struct {
	page
	Rooms     []roomView
	FromTado  []climate.RoomClimate // the ones that are not a room here yet
	TadoOff   bool
	Tokens    []tokenView
	NewToken  string
	Error     string // about whichever form was sent
	AnyPosted bool
	Likes     []roomLike
}

// roomLike is an answer to "what is it like?", for somebody with no thermometer.
type roomLike struct {
	Label  string
	Preset domain.Preset
}

func (l roomLike) Value() string {
	return fmt.Sprintf("%g/%g", l.Preset.TempC, l.Preset.HumidityPct)
}

var roomLikes = []roomLike{
	{"Like most rooms", domain.Preset{TempC: 21, HumidityPct: 50}},
	{"Cool", domain.Preset{TempC: 17, HumidityPct: 55}},
	{"Warm and dry, near a radiator", domain.Preset{TempC: 23, HumidityPct: 35}},
	{"Humid, like a bathroom", domain.Preset{TempC: 22, HumidityPct: 65}},
}

func (s *Server) roomsGET(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	s.renderRooms(w, r, hh, http.StatusOK, roomsData{})
}

func (s *Server) renderRooms(w http.ResponseWriter, r *http.Request, hh domain.Household, status int, d roomsData) {
	ctx := r.Context()
	rooms, err := s.Rooms.List(ctx, hh.ID)
	if err != nil {
		s.internal(w, hh, "listing rooms", err)
		return
	}
	latest, err := s.Climate.LatestSamples(ctx, hh.ID)
	if err != nil {
		s.internal(w, hh, "reading room climate", err)
		return
	}
	tokens, err := s.Tokens.List(ctx, hh.ID)
	if err != nil {
		s.internal(w, hh, "listing household tokens", err)
		return
	}
	d.page = s.settingsPage(r, hh, "rooms")
	d.TadoOff = s.TadoRooms == nil
	d.Likes = roomLikes
	fromTado := s.tadoRooms(ctx, hh)
	nameInTado := map[string]string{}
	for _, room := range fromTado {
		nameInTado[room.RoomID] = room.Name
	}
	have := map[string]bool{}
	for _, room := range rooms {
		v := roomView{ID: room.ID, Name: room.Name, Posted: room.Source == domain.RoomPosted, Preset: room.Preset}
		switch room.Source {
		case domain.RoomPreset:
		case domain.RoomPosted:
			d.AnyPosted = true
			v.URL = strings.TrimRight(s.BaseURL, "/") + readingsPath(room.ID)
		default:
			have[room.TadoRoomID] = true
			if name := nameInTado[room.TadoRoomID]; name != room.Name {
				v.InTado = name
			}
		}
		if at, ok := latest[room.ID]; ok {
			v.Reading = fmt.Sprintf("%.1f °C, %.0f %% humidity, %s", at.TempC, at.HumidityPct, formatTime(at.ObservedAt, hh.Settings.Zone))
		}
		d.Rooms = append(d.Rooms, v)
	}
	for _, room := range fromTado {
		if !have[room.RoomID] {
			d.FromTado = append(d.FromTado, room)
		}
	}
	for _, t := range tokens {
		v := tokenView{ID: t.ID, Name: t.Name, Since: domain.TodayIn(t.CreatedAt, hh.Settings.Zone).String()}
		if t.LastUsedAt != nil {
			v.LastUsed = formatTime(*t.LastUsedAt, hh.Settings.Zone)
		}
		d.Tokens = append(d.Tokens, v)
	}
	s.render(w, status, "settings_rooms.html", d)
}

func readingsPath(room uuid.UUID) string {
	return "/api/v1/rooms/" + room.String() + "/readings"
}

// roomsDone goes back to the page, with what was wrong if something was.
func (s *Server) roomsDone(w http.ResponseWriter, r *http.Request, hh domain.Household, doing string, err error) {
	no := asRefusal(err)
	switch {
	case err == nil:
		s.redirect(w, r, "/settings/rooms")
	case no == nil:
		s.internal(w, hh, doing, err)
	case no.Code == codeNotFound:
		s.notFound(w)
	default:
		d := roomsData{Error: no.Message}
		for _, msg := range no.Fields {
			d.Error = msg
		}
		s.renderRooms(w, r, hh, no.pageStatus(), d)
	}
}

func (s *Server) addRoomPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	in := roomInput{Name: r.PostFormValue("name"), Source: domain.RoomSource(r.PostFormValue("source"))}
	if id := r.PostFormValue("tado_room_id"); id != "" {
		in.TadoRoomID = &id
	}
	if like := r.PostFormValue("like"); like != "" {
		in.Preset = &presetInput{}
		if _, err := fmt.Sscanf(like, "%g/%g", &in.Preset.TempC, &in.Preset.HumidityPct); err != nil {
			in.Preset = nil
		}
	}
	_, err := s.addRoom(r.Context(), hh, in)
	s.roomsDone(w, r, hh, "adding a room", err)
}

func (s *Server) changeRoomPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	in := roomChange{Name: r.PostFormValue("name")}
	temp, humidity := r.PostFormValue("temp_c"), r.PostFormValue("humidity_pct")
	if temp != "" || humidity != "" {
		in.Preset = &presetInput{TempC: choice(temp), HumidityPct: choice(humidity)}
	}
	_, err := s.changeRoom(r.Context(), hh, id, in)
	s.roomsDone(w, r, hh, "changing a room", err)
}

func (s *Server) deleteRoomPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	s.roomsDone(w, r, hh, "deleting a room", s.Rooms.Delete(r.Context(), hh.ID, id))
}

func (s *Server) addTokenPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	_, token, err := s.addToken(r.Context(), hh, r.PostFormValue("name"))
	if err != nil {
		s.roomsDone(w, r, hh, "making a household token", err)
		return
	}
	// Not a redirect: this response is the only place the token is ever shown.
	s.renderRooms(w, r, hh, http.StatusOK, roomsData{NewToken: token})
}

func (s *Server) deleteTokenPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	s.roomsDone(w, r, hh, "deleting a household token", s.Tokens.Delete(r.Context(), hh.ID, id))
}
