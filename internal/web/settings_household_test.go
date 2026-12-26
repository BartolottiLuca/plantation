package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
)

func householdSettingsForm() url.Values {
	return url.Values{"timezone": {"Pacific/Auckland"}, "digest_hour": {"7"}, "latitude": {"-1.5"}, "longitude": {"2.25"}}
}

func householdUI(t *testing.T, extra func(*memDB, *Server)) (memHouseholds, memTargets, *memDB, http.Handler) {
	t.Helper()
	households := memHouseholds{hhA: testHouseholdSettings(), hhB: testHouseholdSettings()}
	targets := memTargets{}
	_, db, mux := testUI(t, func(db *memDB, s *Server) {
		s.Settings, s.Targets, s.Actor = households, targets, households.resolve
		s.Notifier = fakeNotifier{}
		if extra != nil {
			extra(db, s)
		}
	})
	return households, targets, db, mux
}

func TestHouseholdSettingsAreSavedForThatHouseholdOnly(t *testing.T) {
	households, targets, _, mux := householdUI(t, nil)
	targets[hhB] = secretWebhook

	rec := doPOSTAs(t, mux, hhA, "/settings/household", householdSettingsForm())
	assertStatus(t, rec, http.StatusSeeOther)
	page := doGETAs(t, mux, hhA, rec.Header().Get("Location"))
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, "Saved.", `value="Pacific/Auckland"`, `value="7"`, `value="-1.5"`, `value="2.25"`, "No webhook is set")

	assertStatus(t, doPOSTAs(t, mux, hhA, "/settings/household/webhook/delete", nil), http.StatusSeeOther)
	forB := doGETAs(t, mux, hhB, "/settings/household")
	assertContains(t, forB, `value="UTC"`, `value="9"`, `value="51.5"`, "A webhook is set")
	assertNotContains(t, forB, "Saved.")

	noLocation := householdSettingsForm()
	noLocation.Set("latitude", " ")
	noLocation.Set("longitude", "")
	assertStatus(t, doPOSTAs(t, mux, hhA, "/settings/household", noLocation), http.StatusSeeOther)
	if households[hhA].Coordinates != nil {
		t.Error("blank coordinates did not remove the location")
	}
	if households[hhB].Coordinates == nil || targets[hhB] != secretWebhook {
		t.Error("A's changes reached B")
	}
}

func TestRejectedHouseholdSettingsSaveNothing(t *testing.T) {
	tests := []struct {
		name, field, value string
		errorAfter         string // the input the message belongs to
	}{
		{"unknown timezone", "timezone", "Mars/Olympus", "timezone"},
		{"empty timezone", "timezone", "", "timezone"},
		{"the machine's timezone", "timezone", "Local", "timezone"},
		{"hour 24", "digest_hour", "24", "digest_hour"},
		{"negative hour", "digest_hour", "-1", "digest_hour"},
		{"no hour", "digest_hour", "", "digest_hour"},
		{"latitude alone", "longitude", "", "longitude"},
		{"longitude alone", "latitude", "", "latitude"},
		{"latitude 91", "latitude", "91", "latitude"},
		{"longitude -181", "longitude", "-181", "longitude"},
		{"latitude NaN", "latitude", "NaN", "latitude"},
		{"decimal comma", "latitude", "1,5", "latitude"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			households, _, _, mux := householdUI(t, nil)
			before := maps.Clone(households)
			form := householdSettingsForm()
			form.Set(tc.field, tc.value)
			rec := doPOSTAs(t, mux, hhA, "/settings/household", form)
			assertStatus(t, rec, http.StatusBadRequest)
			if !maps.Equal(before, households) {
				t.Error("a rejected form changed the settings")
			}
			if got := fieldWithError(rec); got != tc.errorAfter {
				t.Errorf("the error is beside %q, want %q", got, tc.errorAfter)
			}
			for field, v := range form {
				if v[0] != "" {
					assertContains(t, rec, `name="`+field+`"`, `value="`+v[0]+`"`)
				}
			}
		})
	}
}

// fieldWithError names the only input followed by an error, or lists them all.
func fieldWithError(rec *httptest.ResponseRecorder) string {
	var out []string
	for _, label := range strings.Split(html(rec), `<label for="`)[1:] {
		label, _, _ = strings.Cut(label, "</label>")
		if strings.Contains(label, `class="error"`) {
			id, _, _ := strings.Cut(label, `"`)
			out = append(out, id)
		}
	}
	return strings.Join(out, ",")
}

func TestWebhookIsNeverShown(t *testing.T) {
	const token = "not-for-anyones-eyes"
	good := "https://discord.com/api/webhooks/123/" + token
	_, targets, _, mux := householdUI(t, func(_ *memDB, s *Server) {
		s.LastNotifications = func(context.Context, domain.HouseholdID) (NotificationSnapshot, error) {
			return NotificationSnapshot{Failed: []FailedNotification{
				{DedupeKey: "ops:x", LastError: "https://ptb.discord.com/api/v10/webhooks/123/" + token},
			}}, nil
		}
	})
	post := func(webhook string) *httptest.ResponseRecorder {
		return doPOSTAs(t, mux, hhA, "/settings/household/webhook", url.Values{"webhook": {webhook}})
	}

	responses := []*httptest.ResponseRecorder{post(good)}
	assertStatus(t, responses[0], http.StatusSeeOther)
	if targets[hhA] != good || targets[hhB] != "" {
		t.Fatal("the webhook was not saved for A alone")
	}
	for _, bad := range []string{"", "https://example.org/api/webhooks/123/" + token, good + "/slack", token} {
		rec := post(bad)
		assertStatus(t, rec, http.StatusBadRequest)
		if got := fieldWithError(rec); got != "webhook" {
			t.Errorf("the error is beside %q, want webhook", got)
		}
		responses = append(responses, rec)
	}
	if targets[hhA] != good {
		t.Error("a rejected webhook replaced the stored one")
	}
	bad := householdSettingsForm()
	bad.Set("digest_hour", "24")
	responses = append(responses,
		doPOSTAs(t, mux, hhA, "/settings/household", bad),
		doPOSTAs(t, mux, hhA, "/settings/test-notification", nil))
	for _, path := range []string{"/", "/plants", "/settings/household", "/settings/tado", "/settings/diagnostics"} {
		responses = append(responses, doGETAs(t, mux, hhA, path))
	}
	for i, rec := range responses {
		if strings.Contains(html(rec), token) || strings.Contains(rec.Header().Get("Location"), token) {
			t.Errorf("response %d contains the webhook's token", i)
		}
	}

	assertStatus(t, doPOSTAs(t, mux, hhA, "/settings/household/webhook/delete", nil), http.StatusSeeOther)
	if _, ok := targets[hhA]; ok {
		t.Error("the webhook was not removed")
	}
}

type brokenTargets struct{ memTargets }

func (brokenTargets) HasWebhook(context.Context, domain.HouseholdID) (bool, error) {
	return false, errors.New("connection reset")
}

func TestAnUnreadableTargetIsNotReportedAsNone(t *testing.T) {
	_, _, _, mux := householdUI(t, func(_ *memDB, s *Server) { s.Targets = brokenTargets{} })
	rec := doPOSTAs(t, mux, hhA, "/settings/test-notification", nil)
	assertContains(t, rec, "Test notification failed")
	assertNotContains(t, rec, "no Discord webhook", "connection reset")
}

func TestEachHouseholdReadsItsOwnDate(t *testing.T) {
	// 17 September in Auckland, still 16 September in Los Angeles.
	now := time.Date(2026, time.September, 16, 18, 0, 0, 0, time.UTC)
	households, _, db, mux := householdUI(t, func(_ *memDB, s *Server) { s.Clock = &care.NoopClock{Instant: now} })
	for hh, tc := range map[domain.HouseholdID]struct{ zone, today, tomorrow, dashboard string }{
		hhA: {"Pacific/Auckland", "2026-09-17", "2026-09-18", "status-due_today"},
		hhB: {"America/Los_Angeles", "2026-09-16", "2026-09-17", "status-upcoming"},
	} {
		zone, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		settings := testHouseholdSettings()
		settings.Zone = zone
		households[hh] = settings

		p := mustCreateIn(t, db, hh, domain.Plant{
			Name: "Fern", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor, PotDiameterCM: 18, FExposure: 1, Active: true,
		})
		// Due seven days after 10 September, in either zone.
		watered := time.Date(2026, time.September, 10, 12, 0, 0, 0, zone)
		for _, at := range []time.Time{watered, now} {
			kind := domain.Water
			if at.Equal(now) {
				kind = domain.Prune
			}
			if _, err := db.Add(context.Background(), hh, domain.CareEvent{PlantID: p.ID, Kind: kind, DoneAt: at, Source: "web"}); err != nil {
				t.Fatal(err)
			}
		}

		assertContains(t, doGETAs(t, mux, hh, "/"), tc.dashboard)
		assertContains(t, doGETAs(t, mux, hh, "/plants/"+p.ID.String()), "Prune · "+tc.today+" · web")
		assertContains(t, doGETAs(t, mux, hh, "/plants/new"), `max="`+tc.today+`" value="`+tc.today+`"`)

		form := validPlantForm("Later")
		form.Set("last_watered", tc.tomorrow)
		future := doPOSTAs(t, mux, hh, "/plants/new", form)
		assertStatus(t, future, http.StatusBadRequest)
		assertContains(t, future, "cannot be in the future")
		form.Set("last_watered", tc.today)
		assertStatus(t, doPOSTAs(t, mux, hh, "/plants/new", form), http.StatusSeeOther)
	}
}

func TestDiagnosticsUseTheHouseholdsLocationAndZone(t *testing.T) {
	households, _, _, mux := householdUI(t, func(_ *memDB, s *Server) {
		s.WeatherAge = ageByKey{"51.500,-0.120": testNow.Add(-time.Hour)}
		s.Weather = fakeWeather{}
	})
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	a := testHouseholdSettings()
	a.Zone = auckland
	households[hhA] = a
	b := testHouseholdSettings()
	b.Coordinates = nil
	households[hhB] = b
	assertContains(t, doGETAs(t, mux, hhA, "/settings/diagnostics"), "2026-09-16 23:00 NZST")
	forB := doGETAs(t, mux, hhB, "/settings/diagnostics")
	assertContains(t, forB, "This household has no location")
	assertNotContains(t, forB, "Last fetch")
}

type ageByKey map[string]time.Time

func (a ageByKey) LastFetchedAt(_ context.Context, key string) (time.Time, error) { return a[key], nil }
