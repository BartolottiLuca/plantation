package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/climate/tado"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
)

const (
	secretAccess  = "tado-access-token-secret"
	secretRefresh = "tado-refresh-token-secret"
	secretWebhook = "https://discord.com/api/webhooks/000/secret-webhook"
	secretCoords  = "51.507351,-0.127758"
)

func testSettings(t *testing.T, extra func(*Server)) (*Server, *http.ServeMux) {
	t.Helper()
	s, _, mux := testUI(t, func(_ *memDB, s *Server) {
		if extra != nil {
			extra(s)
		}
	})
	t.Cleanup(func() { cancelTadoFlow(s) })
	return s, mux
}

func cancelTadoFlow(s *Server) {
	if s == nil || s.tadoFlows == nil {
		return
	}
	s.tadoFlows.mu.Lock()
	defer s.tadoFlows.mu.Unlock()
	for _, flow := range s.tadoFlows.flows {
		flow.mu.Lock()
		if flow.cancel != nil {
			flow.cancel()
		}
		flow.mu.Unlock()
	}
}

func assertNoSecrets(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	assertNotContains(t, rec,
		secretAccess, secretRefresh, secretWebhook, secretCoords,
		"device_code=", "access_token", "refresh_token",
	)
}

// fakeTado links per household, as the real client does: WaitForLink links
// whichever household it is handed, with whatever code it is handed.
type fakeTado struct {
	mu sync.Mutex
	// status is every household's link until WaitForLink links it.
	status climate.LinkStatus
	linked map[domain.HouseholdID]climate.LinkStatus
	// waited is the user code each household's WaitForLink was handed.
	waited map[domain.HouseholdID]string
	// codes are handed out by StartDeviceFlow in order; start once they run out.
	codes    []tado.DeviceCode
	start    tado.DeviceCode
	startErr error
	waitErr  error
	waitFn   func(ctx context.Context, hh domain.HouseholdID, dc tado.DeviceCode) error
}

func (f *fakeTado) StartDeviceFlow(context.Context) (tado.DeviceCode, error) {
	if f.startErr != nil {
		return tado.DeviceCode{}, f.startErr
	}
	f.mu.Lock()
	dc := f.start
	if len(f.codes) > 0 {
		dc, f.codes = f.codes[0], f.codes[1:]
	}
	f.mu.Unlock()
	if dc.UserCode == "" {
		dc.UserCode = "WDJB-MJHT"
	}
	if dc.VerificationURI == "" {
		dc.VerificationURI = tadoDeviceLoginURL
	}
	return dc, nil
}

func (f *fakeTado) WaitForLink(ctx context.Context, hh domain.HouseholdID, dc tado.DeviceCode) error {
	f.mu.Lock()
	if f.waited == nil {
		f.waited = map[domain.HouseholdID]string{}
	}
	f.waited[hh] = dc.UserCode
	f.mu.Unlock()
	if f.waitFn != nil {
		if err := f.waitFn(ctx, hh, dc); err != nil {
			return err
		}
	} else if f.waitErr != nil {
		return f.waitErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	st := f.status
	st.State = climate.StateLinked
	if st.HomeID == "" {
		st.HomeID = "home-1"
	}
	if f.linked == nil {
		f.linked = map[domain.HouseholdID]climate.LinkStatus{}
	}
	f.linked[hh] = st
	return nil
}

func (f *fakeTado) waitedWith(hh domain.HouseholdID) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.waited[hh]
}

func (f *fakeTado) Status(_ context.Context, hh domain.HouseholdID) climate.LinkStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.linked[hh]
	if !ok {
		st = f.status
	}
	if st.State == "" {
		st.State = climate.StateUnlinked
	}
	return st
}

type fakeNotifier struct {
	err  error
	sent *[]domain.HouseholdID
}

func (f fakeNotifier) SendOnce(_ context.Context, hh domain.HouseholdID, _, _ string, _ notify.Message) error {
	if f.sent != nil {
		*f.sent = append(*f.sent, hh)
	}
	return f.err
}

type fakeWeatherAge struct {
	at  time.Time
	err error
}

func (f fakeWeatherAge) LastFetchedAt(context.Context, string) (time.Time, error) {
	return f.at, f.err
}

type fakeWeather struct {
	series care.EnvSeries
	err    error
}

func (f fakeWeather) Series(context.Context, domain.Coordinates, domain.Date, domain.Date, domain.Date) (care.EnvSeries, error) {
	return f.series, f.err
}

type fakeSched struct {
	hold bool
	tick time.Time
}

func (f fakeSched) HoldsLock() bool     { return f.hold }
func (f fakeSched) LastTick() time.Time { return f.tick }

func waitPhase(t *testing.T, s *Server, hh domain.HouseholdID, want string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		phase, _, _ := s.tadoFlows.snapshot(hh, s.Clock.Now())
		if phase == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("tado flow never reached %q", want)
}

func TestSettingsTadoUnlinked(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{status: climate.LinkStatus{State: climate.StateUnlinked}}
	})
	rec := doGET(t, mux, "/settings/tado")
	assertStatus(t, rec, http.StatusOK)
	assertNoIndex(t, rec)
	assertContains(t, rec, "not linked", "Link Tado")
	assertNoSecrets(t, rec)
}

func TestSettingsTadoLinkedShowsHomeAndRooms(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{status: climate.LinkStatus{
			State:             climate.StateLinked,
			HomeID:            "home-99",
			AccessExpiresAt:   testNow.Add(8 * time.Minute),
			RefreshObtainedAt: testNow.Add(-2 * time.Hour),
		}}
		s.TadoRooms = roomsByHousehold{hhA: {
			{RoomID: "r1", Name: "Kitchen"},
			{RoomID: "r2", Name: "Studio"},
		}}
	})
	rec := doGET(t, mux, "/settings/tado")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "home-99", "Kitchen", "Studio", "Linked")
	assertNoSecrets(t, rec)
}

func TestSettingsTadoNeedsReauthIsRecoveryPath(t *testing.T) {
	s, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{
			status: climate.LinkStatus{State: climate.StateNeedsReauth, HomeID: "home-old"},
			start: tado.DeviceCode{
				UserCode:        "REAU-1234",
				VerificationURI: tadoDeviceLoginURL,
				ExpiresAt:       testNow.Add(5 * time.Minute),
			},
			waitFn: func(ctx context.Context, _ domain.HouseholdID, _ tado.DeviceCode) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}
	})
	rec := doGET(t, mux, "/settings/tado")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "authorized again", "Re-link Tado")
	assertNoSecrets(t, rec)

	post := doPOST(t, mux, "/settings/tado", nil)
	assertStatus(t, post, http.StatusOK)
	assertNoIndex(t, post)
	assertContains(t, post, "REAU-1234", tadoDeviceLoginURL, "Waiting for authorization")
	assertNoSecrets(t, post)
	if phase, _, _ := s.tadoFlows.snapshot(hhA, s.Clock.Now()); phase != flowWaiting {
		t.Fatalf("phase = %q, want waiting", phase)
	}
}

func TestSettingsTadoExpiredDeviceCode(t *testing.T) {
	s, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{
			status: climate.LinkStatus{State: climate.StateUnlinked},
			start: tado.DeviceCode{
				UserCode:        "EXPD-0001",
				VerificationURI: tadoDeviceLoginURL,
				ExpiresAt:       testNow.Add(-time.Second),
			},
			waitErr: tado.ErrDeviceCodeExpired,
		}
	})
	post := doPOST(t, mux, "/settings/tado", nil)
	assertStatus(t, post, http.StatusOK)
	assertContains(t, post, "expired")
	assertNoSecrets(t, post)

	waitPhase(t, s, hhA, flowExpired)
	st := doGET(t, mux, "/settings/tado/status")
	assertStatus(t, st, http.StatusOK)
	assertNoIndex(t, st)
	assertContains(t, st, "expired")
	assertNoSecrets(t, st)
}

func TestSettingsTadoDisabled(t *testing.T) {
	_, mux := testSettings(t, nil)
	rec := doGET(t, mux, "/settings/tado")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Tado is disabled")
	assertNoSecrets(t, rec)

	post := doPOST(t, mux, "/settings/tado", nil)
	assertStatus(t, post, http.StatusOK)
	assertContains(t, post, "Tado is disabled")
}

func TestSettingsTadoPOSTThenLinked(t *testing.T) {
	authorized := make(chan struct{})
	s, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{
			status: climate.LinkStatus{State: climate.StateUnlinked},
			start: tado.DeviceCode{
				UserCode:        "LINK-9999",
				VerificationURI: tadoDeviceLoginURL,
				ExpiresAt:       testNow.Add(5 * time.Minute),
			},
			waitFn: func(ctx context.Context, _ domain.HouseholdID, _ tado.DeviceCode) error {
				select {
				case <-authorized:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
		}
		s.TadoRooms = roomsByHousehold{hhA: {{RoomID: "r1", Name: "Conservatory"}}}
	})
	post := doPOST(t, mux, "/settings/tado", nil)
	assertStatus(t, post, http.StatusOK)
	assertContains(t, post, "LINK-9999", "Waiting for authorization")
	close(authorized)
	waitPhase(t, s, hhA, flowLinked)
	st := doGET(t, mux, "/settings/tado/status")
	assertContains(t, st, "home-1", "Conservatory", "Tado is linked")
	assertNoSecrets(t, st)
}

func TestSettingsDiagnosticsStaleWeather(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.WeatherAge = fakeWeatherAge{at: testNow.Add(-72 * time.Hour)}
		s.Weather = fakeWeather{series: care.EnvSeries{
			OutdoorStale: true,
			Days:         []care.DayEnv{{Estimated: true}},
		}}
		s.Tado = &fakeTado{status: climate.LinkStatus{
			State:             climate.StateLinked,
			AccessExpiresAt:   testNow.Add(8 * time.Minute),
			RefreshObtainedAt: testNow.Add(-22 * 24 * time.Hour),
		}}
		s.Scheduler = fakeSched{hold: true, tick: testNow.Add(-2 * time.Minute)}
	})
	rec := doGET(t, mux, "/settings/diagnostics")
	assertStatus(t, rec, http.StatusOK)
	assertNoIndex(t, rec)
	assertContains(t, rec,
		"Outdoor stale", "yes",
		"Estimated days",
		"Weather is stale",
		"linked",
		"expires in",
		"21 or more days",
		"this pod holds the lock",
	)
	assertNotContains(t, rec, "51.5", "-0.12")
	assertNoSecrets(t, rec)
}

func TestSettingsDiagnosticsWeatherDisabled(t *testing.T) {
	_, mux := testSettings(t, nil)
	rec := doGET(t, mux, "/settings/diagnostics")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Weather is disabled", "Tado is disabled", "Scheduler is not running", "Species")
	assertNoSecrets(t, rec)
}

func TestSettingsDiagnosticsFailedDigest(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.LastDigestFailed = func(context.Context, domain.HouseholdID) bool { return true }
		s.LastNotifications = func(context.Context, domain.HouseholdID) (NotificationSnapshot, error) {
			return NotificationSnapshot{
				LastStatus:      "failed",
				LastAt:          testNow.Add(-time.Hour),
				SkippedThisWeek: 3,
				Failed: []FailedNotification{{
					DedupeKey: "digest:2026-09-16",
					LastError: "discord returned status 404",
				}, {
					DedupeKey: "ops:send",
					LastError: "post failed: " + secretWebhook,
				}},
			}, nil
		}
	})
	rec := doGET(t, mux, "/settings/diagnostics")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Last digest failed", "digest:2026-09-16", "discord returned status 404", "Skipped days this week: 3", "operation failed")
	assertNoSecrets(t, rec)
}

func TestSettingsTestNotificationSaysWhyNothingWasSent(t *testing.T) {
	sent := []domain.HouseholdID{}
	tests := []struct {
		name     string
		notifier notify.Notifier
		targets  memTargets
		want     string
	}{
		{"off for the deployment", nil, memTargets{hhA: secretWebhook}, "Notifications are off for this deployment"},
		{"no webhook", fakeNotifier{sent: &sent}, memTargets{hhB: secretWebhook}, "This household has no Discord webhook"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, mux := testSettings(t, func(s *Server) {
				if tc.notifier != nil {
					s.Notifier = tc.notifier
				}
				s.Targets = tc.targets
			})
			page := doGET(t, mux, "/settings/diagnostics")
			assertContains(t, page, tc.want)
			assertNoSecrets(t, page)

			rec := doPOST(t, mux, "/settings/test-notification", nil)
			assertStatus(t, rec, http.StatusOK)
			assertNoIndex(t, rec)
			assertContains(t, rec, tc.want, "Nothing was sent")
			assertNotContains(t, rec, "Test notification sent")
			assertNoSecrets(t, rec)
		})
	}
	if len(sent) != 0 {
		t.Errorf("sent for %v with no webhook", sent)
	}
}

func TestSettingsTestNotificationFailure(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Notifier = fakeNotifier{err: errors.New("discord returned status 500")}
		s.BaseURL = "https://plantation.example"
	})
	rec := doPOST(t, mux, "/settings/test-notification", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Test notification failed", "discord returned status 500")
	assertNoSecrets(t, rec)
}

func TestSettingsTestNotificationWebhookRedacted(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Notifier = fakeNotifier{err: errors.New("dial " + secretWebhook)}
	})
	rec := doPOST(t, mux, "/settings/test-notification", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Test notification failed", "operation failed")
	assertNoSecrets(t, rec)
}

func TestSettingsTestNotificationSuccess(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Notifier = fakeNotifier{}
		s.BaseURL = "https://plantation.example"
	})
	rec := doPOST(t, mux, "/settings/test-notification", nil)
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Test notification sent")
	assertNoSecrets(t, rec)
}

func TestSettingsWriteTokenOnPOST(t *testing.T) {
	clock := &care.NoopClock{Instant: testNow}
	db := newMem(clock)
	db.addSpecies(fixtureSpecies())
	s := NewServer(Server{
		Actor:      headerActor,
		Plants:     db,
		Rooms:      newMemRooms(),
		Climate:    newMemRooms(),
		Tokens:     &memTokens{},
		Species:    memSpecies{db},
		Events:     db,
		Clock:      clock,
		WriteToken: "secret",
		Tado: &fakeTado{
			waitFn: func(ctx context.Context, _ domain.HouseholdID, _ tado.DeviceCode) error {
				<-ctx.Done()
				return ctx.Err()
			},
		},
		Notifier: fakeNotifier{},
	})
	mux := http.NewServeMux()
	s.Register(mux)
	t.Cleanup(func() { cancelTadoFlow(s) })

	for _, path := range []string{
		"/settings/tado", "/settings/test-notification", "/settings/household",
		"/settings/household/webhook", "/settings/household/webhook/delete",
	} {
		denied := doPOST(t, mux, path, nil)
		assertStatus(t, denied, http.StatusUnauthorized)
		assertNoIndex(t, denied)
	}
	ok := doPOSTHdr(t, mux, "/settings/tado", nil, http.Header{"Authorization": {"Bearer secret"}})
	assertStatus(t, ok, http.StatusOK)
	assertContains(t, ok, "WDJB-MJHT")
}

func TestSettingsMutationsArePOSTOnly(t *testing.T) {
	_, mux := testSettings(t, func(s *Server) {
		s.Tado = &fakeTado{}
		s.Notifier = fakeNotifier{}
	})
	for _, path := range []string{"/settings/test-notification", "/settings/household/webhook", "/settings/household/webhook/delete"} {
		rec := doGET(t, mux, path)
		if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther {
			t.Errorf("GET %s status = %d", path, rec.Code)
		}
	}
}
