package web

import (
	"context"
	"errors"
	"fmt"
	"math"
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
	Errors     fieldErrors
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
	}
}

// input reads what was typed. A number it cannot read becomes one that
// settingsInput.check refuses.
func (f *householdForm) input() settingsInput {
	in := settingsInput{Timezone: f.Timezone, DigestHour: -1, Latitude: degrees(f.Latitude), Longitude: degrees(f.Longitude)}
	if n, err := strconv.Atoi(f.DigestHour); err == nil {
		in.DigestHour = n
	}
	return in
}

func degrees(raw string) *float64 {
	if raw == "" {
		return nil
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		v = math.NaN()
	}
	return &v
}

// settingsInput is a household's settings as a person gives them. Its JSON is
// the API's.
type settingsInput struct {
	Timezone   string   `json:"timezone" doc:"An IANA name, such as Europe/Rome."`
	DigestHour int      `json:"digest_hour" doc:"From 0 to 23, in that timezone."`
	Latitude   *float64 `json:"latitude" doc:"From -90 to 90. Null with longitude: no forecast is used."`
	Longitude  *float64 `json:"longitude" doc:"From -180 to 180."`
}

func (in settingsInput) check() (domain.HouseholdSettings, fieldErrors) {
	errs := fieldErrors{}
	var out domain.HouseholdSettings
	zone, err := parseZone(in.Timezone)
	if err != nil {
		errs.set("timezone", unknownTimezone)
	}
	out.Zone = zone

	out.DigestHour = in.DigestHour
	if in.DigestHour < 0 || in.DigestHour > 23 {
		errs.set("digest_hour", "Enter a whole hour from 0 to 23")
	}

	within := func(field string, v, limit float64) {
		// Written this way round so NaN, which a form can send, is refused.
		if !(v >= -limit && v <= limit) {
			errs.set(field, fmt.Sprintf("Enter a number from -%g to %g, with a point for decimals", limit, limit))
		}
	}
	switch {
	case in.Latitude == nil && in.Longitude == nil:
	case in.Latitude == nil:
		errs.set("latitude", "Enter a latitude too, or leave both empty")
	case in.Longitude == nil:
		errs.set("longitude", "Enter a longitude too, or leave both empty")
	default:
		within("latitude", *in.Latitude, 90)
		within("longitude", *in.Longitude, 180)
		out.Coordinates = &domain.Coordinates{Lat: *in.Latitude, Lon: *in.Longitude}
	}
	return out, errs
}

// parseZone is time.LoadLocation without its reading of "" as UTC.
func parseZone(name string) (*time.Location, error) {
	if name == "" {
		return nil, errors.New("no timezone given")
	}
	return time.LoadLocation(name)
}

func (s *Server) saveSettings(ctx context.Context, hh domain.Household, in settingsInput) (domain.HouseholdSettings, error) {
	if s.Settings == nil {
		return domain.HouseholdSettings{}, &refusal{Code: codeUnavailable, Message: "Household settings are not configured."}
	}
	settings, errs := in.check()
	if err := errs.refusal(); err != nil {
		return domain.HouseholdSettings{}, err
	}
	err := s.Settings.UpdateSettings(ctx, hh.ID, settings)
	if errors.Is(err, store.ErrInvalidTimezone) {
		return domain.HouseholdSettings{}, invalid("timezone", unknownTimezone)
	}
	return settings, err
}

var noTargets = &refusal{Code: codeUnavailable, Message: "Notification targets are not configured."}

func (s *Server) setWebhook(ctx context.Context, hh domain.Household, url string) error {
	if s.Targets == nil {
		return noTargets
	}
	webhook, err := notify.ParseWebhook(url)
	if err != nil {
		return invalid("url", err.Error())
	}
	return s.Targets.SetWebhook(ctx, hh.ID, webhook)
}

func (s *Server) clearWebhook(ctx context.Context, hh domain.Household) error {
	if s.Targets == nil {
		return noTargets
	}
	return s.Targets.ClearWebhook(ctx, hh.ID)
}

func (s *Server) settingsHouseholdGET(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	s.renderHousehold(w, r, hh, http.StatusOK, householdPageData{
		Form:  formFromSettings(hh.Settings),
		Saved: r.URL.Query().Get("saved") == "1",
	})
}

func (s *Server) settingsHouseholdPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	f := parseHouseholdForm(r)
	_, err := s.saveSettings(r.Context(), hh, f.input())
	s.householdDone(w, r, hh, "saving household settings", err, func(no *refusal) householdPageData {
		f.Errors = no.Fields
		return householdPageData{Form: f}
	})
}

func (s *Server) settingsWebhookPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	err := s.setWebhook(r.Context(), hh, r.FormValue("webhook"))
	s.householdDone(w, r, hh, "saving notification target", err, func(no *refusal) householdPageData {
		return householdPageData{Form: formFromSettings(hh.Settings), WebhookError: "Not saved: " + no.Fields["url"]}
	})
}

func (s *Server) settingsWebhookDeletePOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	s.householdDone(w, r, hh, "removing notification target", s.clearWebhook(r.Context(), hh), nil)
}

// householdDone goes back to the page, which refused fills in when a value was
// not accepted.
func (s *Server) householdDone(w http.ResponseWriter, r *http.Request, hh domain.Household, doing string, err error, refused func(*refusal) householdPageData) {
	no := asRefusal(err)
	switch {
	case err == nil:
		s.redirect(w, r, "/settings/household?saved=1")
	case no == nil:
		s.internal(w, hh, doing, err)
	case no.Code == codeInvalid:
		s.renderHousehold(w, r, hh, no.pageStatus(), refused(no))
	default:
		http.Error(w, no.Message, no.pageStatus())
	}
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
