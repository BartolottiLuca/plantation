package web

import (
	"context"
	"fmt"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

type apiHousehold struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

type apiSettings struct {
	settingsInput
	HasWebhook bool `json:"has_webhook" doc:"Whether a Discord webhook is set. Which one is never shown."`
}

func (s *Server) apiSettings(c *apiCall, _ nothing) (apiSettings, error) {
	return s.apiSettingsOf(c.Context(), c.Household)
}

func (s *Server) apiSettingsOf(ctx context.Context, hh domain.Household) (apiSettings, error) {
	has, err := s.hasWebhook(ctx, hh)
	if err != nil {
		return apiSettings{}, fmt.Errorf("checking notification target: %w", err)
	}
	in := settingsInput{Timezone: hh.Settings.Zone.String(), DigestHour: hh.Settings.DigestHour}
	if at := hh.Settings.Coordinates; at != nil {
		in.Latitude, in.Longitude = &at.Lat, &at.Lon
	}
	return apiSettings{settingsInput: in, HasWebhook: has}, nil
}

func (s *Server) apiChangeSettings(c *apiCall, in settingsInput) (apiSettings, error) {
	saved, err := s.saveSettings(c.Context(), c.Household, in)
	if err != nil {
		return apiSettings{}, err
	}
	hh := c.Household
	hh.Settings = saved
	return s.apiSettingsOf(c.Context(), hh)
}

type apiWebhook struct {
	URL string `json:"url" doc:"A Discord webhook."`
}

func (s *Server) apiSetWebhook(c *apiCall, in apiWebhook) (nothing, error) {
	return nothing{}, s.setWebhook(c.Context(), c.Household, in.URL)
}

func (s *Server) apiClearWebhook(c *apiCall, _ nothing) (nothing, error) {
	return nothing{}, s.clearWebhook(c.Context(), c.Household)
}

type apiTestNotification struct {
	Sent  bool    `json:"sent"`
	Error *string `json:"error" doc:"Why it was not."`
}

func (s *Server) apiTestNotification(c *apiCall, _ nothing) (apiTestNotification, error) {
	switch got := s.sendTestNotification(c.Context(), c.Household); {
	case got.Off:
		return apiTestNotification{}, &refusal{Code: codeUnavailable, Message: "Notifications are switched off here."}
	case got.NoWebhook:
		return apiTestNotification{}, &refusal{Code: codeConflict, Message: "The household has no webhook to send to."}
	default:
		return apiTestNotification{Sent: got.OK, Error: orNull(got.Error)}, nil
	}
}

var tadoOff = &refusal{Code: codeUnavailable, Message: "Tado is switched off here."}

type apiTado struct {
	State  string       `json:"state" doc:"unlinked, linked or needs_reauth."`
	HomeID *string      `json:"home_id"`
	Link   *apiTadoLink `json:"link" doc:"The attempt at linking that was last begun, if this server remembers one."`
}

type apiTadoLink struct {
	Phase           string     `json:"phase" doc:"waiting, linked, expired, denied or failed."`
	UserCode        string     `json:"user_code"`
	VerificationURI string     `json:"verification_uri" doc:"Where a person enters user_code."`
	ExpiresAt       *time.Time `json:"expires_at"`
	Message         string     `json:"message"`
}

func (s *Server) apiTado(c *apiCall, _ nothing) (apiTado, error) {
	if s.Tado == nil {
		return apiTado{}, tadoOff
	}
	ctx, cancel := context.WithTimeout(c.Context(), tadoFlowHTTPTimeout)
	defer cancel()
	st := s.Tado.Status(ctx, c.Household.ID)
	out := apiTado{State: st.State, HomeID: orNull(st.HomeID)}
	if phase, errText, dc := s.tadoFlows.snapshot(c.Household.ID, s.Clock.Now()); phase != "" {
		out.Link = &apiTadoLink{
			Phase: phase, UserCode: dc.UserCode, VerificationURI: verificationURI(dc),
			ExpiresAt: orNoTime(dc.ExpiresAt), Message: flowMessage(phase, errText),
		}
	}
	return out, nil
}

func orNoTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *Server) apiLinkTado(c *apiCall, _ nothing) (apiTado, error) {
	if s.Tado == nil {
		return apiTado{}, tadoOff
	}
	if msg := s.startTadoFlow(c.Context(), c.Household); msg != "" {
		return apiTado{}, &refusal{Code: codeUnavailable, Message: "Tado did not start the link: " + msg}
	}
	return s.apiTado(c, nothing{})
}

type apiTadoRoom struct {
	TadoRoomID string     `json:"tado_room_id"`
	Name       string     `json:"name"`
	RoomID     *uuid.UUID `json:"room_id" doc:"The room it is here. Null when it has not been added."`
}

func (s *Server) apiTadoRooms(c *apiCall, _ nothing) (apiList[apiTadoRoom], error) {
	var out apiList[apiTadoRoom]
	if s.TadoRooms == nil {
		return out, tadoOff
	}
	rooms, err := s.Rooms.List(c.Context(), c.Household.ID)
	if err != nil {
		return out, fmt.Errorf("listing rooms: %w", err)
	}
	here := map[string]uuid.UUID{}
	for _, r := range rooms {
		if r.TadoRoomID != "" {
			here[r.TadoRoomID] = r.ID
		}
	}
	for _, r := range s.tadoRooms(c.Context(), c.Household) {
		room := apiTadoRoom{TadoRoomID: r.RoomID, Name: r.Name}
		if id, ok := here[r.RoomID]; ok {
			room.RoomID = &id
		}
		out.Items = append(out.Items, room)
	}
	return out, nil
}

type apiDiagnostics struct {
	Weather       apiWeatherDiagnosis   `json:"weather"`
	Tado          apiTadoDiagnosis      `json:"tado"`
	Notifications apiNotifyDiagnosis    `json:"notifications"`
	Scheduler     apiSchedulerDiagnosis `json:"scheduler"`
	SpeciesCount  *int                  `json:"species_count"`
}

type apiWeatherDiagnosis struct {
	Enabled       bool       `json:"enabled" doc:"For the whole deployment."`
	HasLocation   bool       `json:"has_location"`
	Available     bool       `json:"available" doc:"False when it could not be read just now."`
	LastFetchedAt *time.Time `json:"last_fetched_at"`
	Stale         bool       `json:"stale"`
	Estimated     bool       `json:"estimated" doc:"Some days of it are guesses that fill a gap."`
}

type apiTadoDiagnosis struct {
	Enabled           bool       `json:"enabled" doc:"For the whole deployment."`
	State             *string    `json:"state"`
	AccessExpiresAt   *time.Time `json:"access_expires_at"`
	RefreshObtainedAt *time.Time `json:"refresh_obtained_at"`
	RelinkSoon        bool       `json:"relink_soon" doc:"The refresh token is old enough that it may run out."`
}

type apiNotifyDiagnosis struct {
	Enabled          bool                    `json:"enabled" doc:"For the whole deployment."`
	HasWebhook       bool                    `json:"has_webhook"`
	LastDigestFailed bool                    `json:"last_digest_failed"`
	HistoryKnown     bool                    `json:"history_known" doc:"When it is false, what follows is empty."`
	LastStatus       *string                 `json:"last_status"`
	LastAt           *time.Time              `json:"last_at"`
	SkippedThisWeek  int                     `json:"skipped_this_week"`
	Failed           []apiFailedNotification `json:"failed"`
}

type apiFailedNotification struct {
	DedupeKey string `json:"dedupe_key"`
	Error     string `json:"error"`
}

type apiSchedulerDiagnosis struct {
	Running   bool       `json:"running"`
	HoldsLock bool       `json:"holds_lock" doc:"This replica is the one that acts."`
	TickedAt  *time.Time `json:"ticked_at"`
}

func (s *Server) apiDiagnostics(c *apiCall, _ nothing) (apiDiagnostics, error) {
	ctx, hh := c.Context(), c.Household
	var out apiDiagnostics

	w := s.weatherDiag(ctx, hh)
	out.Weather = apiWeatherDiagnosis{
		Enabled: !w.Disabled, HasLocation: hh.Settings.Coordinates != nil, Available: !w.Disabled && !w.NoLocation && !w.Unavailable,
		LastFetchedAt: orNoTime(w.LastFetchAt), Stale: w.OutdoorStale, Estimated: w.Estimated,
	}
	t := s.tadoDiag(ctx, hh)
	out.Tado = apiTadoDiagnosis{
		Enabled: !t.Disabled, State: orNull(t.State), AccessExpiresAt: orNoTime(t.Link.AccessExpiresAt),
		RefreshObtainedAt: orNoTime(t.Link.RefreshObtainedAt), RelinkSoon: t.ReauthWarning,
	}
	n := s.notifyDiag(ctx, hh)
	out.Notifications = apiNotifyDiagnosis{
		Enabled: !n.Off, HasWebhook: !n.Off && !n.NoWebhook, LastDigestFailed: n.LastDigestFailed, HistoryKnown: !n.HistoryUnknown,
		LastStatus: orNull(n.LastStatus), LastAt: orNoTime(n.LastSentAt), SkippedThisWeek: n.SkippedThisWeek,
	}
	for _, f := range n.Failed {
		out.Notifications.Failed = append(out.Notifications.Failed, apiFailedNotification{DedupeKey: f.DedupeKey, Error: f.LastError})
	}
	d := s.schedDiag(hh)
	out.Scheduler = apiSchedulerDiagnosis{Running: d.Running, HoldsLock: d.HoldsLock, TickedAt: orNoTime(d.TickedAt)}
	if cat := s.catalogDiag(ctx, hh); !cat.Unavailable {
		out.SpeciesCount = &cat.SpeciesCount
	}
	return out, nil
}
