package weather

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
)

func TestLocationsKeepTheirOwnWeather(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	day := domain.Date{Year: 2026, Month: time.September, Day: 15}
	here, there := domain.Coordinates{Lat: 1, Lon: 2}, domain.Coordinates{Lat: 3, Lon: 4}
	st := newFakeStore()
	st.lastFetched = now
	provider := &fakeProvider{}
	svc := NewService(provider, st, fixedClock{now}, nil)
	for at, et0 := range map[domain.Coordinates]float64{here: 1, there: 9} {
		provider.days = []DailyWeather{{Date: day, Kind: KindObserved, ET0MM: &et0}}
		if err := svc.Refresh(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	for at, want := range map[domain.Coordinates]float64{here: 1, there: 9} {
		got, err := svc.Series(ctx, at, day.AddDays(1), day, day)
		if err != nil || len(got.Days) != 1 || got.Days[0].ET0MM != want {
			t.Errorf("Series(%v) = %+v, %v; want its own ET0 %v", at, got.Days, err, want)
		}
	}
}

func TestTrailingMeanEndsBeforeTheHouseholdsToday(t *testing.T) {
	// 05:00 UTC on the 16th is still the 15th in Los Angeles.
	now := time.Date(2026, 9, 16, 5, 0, 0, 0, time.UTC)
	today := domain.Date{Year: 2026, Month: time.September, Day: 15}
	st := newFakeStore()
	st.lastFetched = now.Add(-72 * time.Hour)
	yesterday, sameDay := 2.0, 8.0
	st.put(store.WeatherDay{LocationKey: somewhere.Key(), Date: today.AddDays(-1), Kind: store.WeatherObserved, ET0MM: &yesterday})
	st.put(store.WeatherDay{LocationKey: somewhere.Key(), Date: today, Kind: store.WeatherObserved, ET0MM: &sameDay})

	got, err := svc(st, fixedClock{now}).Series(context.Background(), somewhere, today, today.AddDays(1), today.AddDays(1))
	if err != nil || len(got.Days) != 1 {
		t.Fatalf("Series = %+v, %v", got, err)
	}
	if got.Days[0].ET0MM != yesterday {
		t.Errorf("filled ET0 = %v, want %v from the days before the household's today", got.Days[0].ET0MM, yesterday)
	}
}

func TestNoCoordinateReachesALogOrAnError(t *testing.T) {
	at := domain.Coordinates{Lat: 12.345, Lon: -67.891}
	status := func(code int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("no data for " + r.URL.RawQuery))
		}))
	}
	bad, broken, refused := status(http.StatusBadRequest), status(http.StatusInternalServerError), status(http.StatusOK)
	defer bad.Close()
	defer broken.Close()
	refused.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer slow.Close()

	failingStore := newFakeStore()
	failingStore.upsertErr, failingStore.rangeErr = errors.New("boom"), errors.New("boom")

	for name, tc := range map[string]struct {
		url     string
		st      Store
		timeout time.Duration
	}{
		"400 quoting the query": {bad.URL, newFakeStore(), 5 * time.Second},
		"500":                   {broken.URL, newFakeStore(), 5 * time.Second},
		"connection refused":    {refused.URL, newFakeStore(), 5 * time.Second},
		"timeout":               {slow.URL, newFakeStore(), 50 * time.Millisecond},
		"unusable URL":          {"http://bad host", newFakeStore(), 5 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), tc.timeout)
			defer cancel()
			var log bytes.Buffer
			client := &Client{BaseURL: tc.url}
			svc := NewService(client, tc.st, fixedClock{time.Now()}, slog.New(slog.NewTextHandler(&log, nil)))
			for _, err := range []error{svc.Refresh(ctx, at), RunBackfill(ctx, client, tc.st, at, 30)} {
				if err == nil {
					t.Fatal("want an error")
				}
				assertNoCoordinate(t, err.Error()+log.String())
			}
		})
	}
	t.Run("store failure and success", func(t *testing.T) {
		var log bytes.Buffer
		et0 := 1.0
		provider := &fakeProvider{days: []DailyWeather{{Kind: KindObserved, ET0MM: &et0}}}
		svc := NewService(provider, failingStore, fixedClock{time.Now()}, slog.New(slog.NewTextHandler(&log, nil)))
		err := svc.Refresh(context.Background(), at)
		_, serr := svc.Series(context.Background(), at, domain.Date{}, domain.Date{}, domain.Date{})
		if err == nil || serr == nil {
			t.Fatal("want errors")
		}
		svc.Store = newFakeStore()
		if err := svc.Refresh(context.Background(), at); err != nil {
			t.Fatal(err)
		}
		if log.Len() == 0 {
			t.Fatal("a refresh logged nothing, so this proves nothing")
		}
		assertNoCoordinate(t, err.Error()+serr.Error()+log.String())
	})
}

func assertNoCoordinate(t *testing.T, s string) {
	t.Helper()
	for _, c := range []string{"12.3", "67.8"} {
		if strings.Contains(s, c) {
			t.Errorf("a coordinate leaked: %s", s)
		}
	}
}
