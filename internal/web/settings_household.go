package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/store"
)

const unknownTimezone = "Not a timezone name we know. Try one such as Europe/Rome"

type householdForm struct {
	Timezone   string
	DigestHour string
	Latitude   string
	Longitude  string
	Errors     map[string]string
}

type householdPageData struct {
	page
	Form             householdForm
	Saved            bool
	HasWebhook       bool
	WebhookError     string
	NotificationsOff bool
}

func formFromSettings(s domain.HouseholdSettings) householdForm {
	f := householdForm{Timezone: s.Zone.String(), DigestHour: strconv.Itoa(s.DigestHour)}
	if at := s.Coordinates; at != nil {
		f.Latitude = strconv.FormatFloat(at.Lat, 'f', -1, 64)
		f.Longitude = strconv.FormatFloat(at.Lon, 'f', -1, 64)
	}
	return f
}

func parseHouseholdForm(r *http.Request) householdForm {
	return householdForm{
		Timezone:   strings.TrimSpace(r.FormValue("timezone")),
		DigestHour: strings.TrimSpace(r.FormValue("digest_hour")),
		Latitude:   strings.TrimSpace(r.FormValue("latitude")),
		Longitude:  strings.TrimSpace(r.FormValue("longitude")),
		Errors:     map[string]string{},
	}
}

func (f *householdForm) settings() domain.HouseholdSettings {
	var out domain.HouseholdSettings
	zone, err := parseZone(f.Timezone)
	if err != nil {
		f.Errors["timezone"] = unknownTimezone
	}
	out.Zone = zone

	out.DigestHour, err = strconv.Atoi(f.DigestHour)
	if err != nil || out.DigestHour < 0 || out.DigestHour > 23 {
		f.Errors["digest_hour"] = "Enter a whole hour from 0 to 23"
	}

	switch {
	case f.Latitude == "" && f.Longitude == "":
	case f.Latitude == "":
		f.Errors["latitude"] = "Enter a latitude too, or leave both empty"
	case f.Longitude == "":
		f.Errors["longitude"] = "Enter a longitude too, or leave both empty"
	default:
		out.Coordinates = &domain.Coordinates{
			Lat: f.degrees("latitude", f.Latitude, 90),
			Lon: f.degrees("longitude", f.Longitude, 180),
		}
	}
	return out
}

// parseZone is time.LoadLocation without its reading of "" as UTC.
func parseZone(name string) (*time.Location, error) {
	if name == "" {
		return nil, errors.New("no timezone given")
	}
	return time.LoadLocation(name)
}

func (f *householdForm) degrees(field, raw string, limit float64) float64 {
	v, err := strconv.ParseFloat(raw, 64)
	// Written this way round so NaN, which ParseFloat accepts, is refused.
	if err != nil || !(v >= -limit && v <= limit) {
		n := strconv.FormatFloat(limit, 'f', -1, 64)
		f.Errors[field] = "Enter a number from -" + n + " to " + n + ", with a point for decimals"
	}
	return v
}

func (s *Server) settingsHouseholdGET(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	s.renderHousehold(w, r, hh, http.StatusOK, householdPageData{
		Form:  formFromSettings(hh.Settings),
		Saved: r.URL.Query().Get("saved") == "1",
	})
}

func (s *Server) settingsHouseholdPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	if s.Settings == nil {
		http.Error(w, "household settings are not configured", http.StatusServiceUnavailable)
		return
	}
	f := parseHouseholdForm(r)
	settings := f.settings()
	if len(f.Errors) == 0 {
		err := s.Settings.UpdateSettings(r.Context(), hh.ID, settings)
		switch {
		case errors.Is(err, store.ErrInvalidTimezone):
			f.Errors["timezone"] = unknownTimezone
		case err != nil:
			s.internal(w, hh, "saving household settings", err)
			return
		}
	}
	if len(f.Errors) > 0 {
		s.renderHousehold(w, r, hh, http.StatusBadRequest, householdPageData{Form: f})
		return
	}
	s.redirect(w, r, "/settings/household?saved=1")
}

func (s *Server) settingsWebhookPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	if s.Targets == nil {
		http.Error(w, "notification targets are not configured", http.StatusServiceUnavailable)
		return
	}
	webhook, err := notify.ParseWebhook(r.FormValue("webhook"))
	if err != nil {
		s.renderHousehold(w, r, hh, http.StatusBadRequest, householdPageData{
			Form: formFromSettings(hh.Settings), WebhookError: "Not saved: " + err.Error(),
		})
		return
	}
	if err := s.Targets.SetWebhook(r.Context(), hh.ID, webhook); err != nil {
		s.internal(w, hh, "saving notification target", err)
		return
	}
	s.redirect(w, r, "/settings/household?saved=1")
}

func (s *Server) settingsWebhookDeletePOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	if s.Targets == nil {
		http.Error(w, "notification targets are not configured", http.StatusServiceUnavailable)
		return
	}
	if err := s.Targets.ClearWebhook(r.Context(), hh.ID); err != nil {
		s.internal(w, hh, "removing notification target", err)
		return
	}
	s.redirect(w, r, "/settings/household?saved=1")
}

func (s *Server) hasWebhook(ctx context.Context, hh domain.Household) (bool, error) {
	if s.Targets == nil {
		return false, nil
	}
	return s.Targets.HasWebhook(ctx, hh.ID)
}

func (s *Server) renderHousehold(w http.ResponseWriter, r *http.Request, hh domain.Household, status int, data householdPageData) {
	has, err := s.hasWebhook(r.Context(), hh)
	if err != nil {
		s.internal(w, hh, "checking notification target", err)
		return
	}
	data.page = s.settingsPage(r, hh, "household")
	data.HasWebhook = has
	data.NotificationsOff = s.Notifier == nil
	s.render(w, status, "settings_household.html", data)
}
