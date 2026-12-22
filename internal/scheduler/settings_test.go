package scheduler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

func mustZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// stampedNotify remembers when each key was first sent.
type stampedNotify struct {
	*fakeNotify
	clk *testClock
	at  map[sendKey]time.Time
}

func (s *stampedNotify) SendOnce(ctx context.Context, hh domain.HouseholdID, key, kind string, msg notify.Message) error {
	k := sendKey{hh: hh, key: key}
	if _, ok := s.at[k]; !ok {
		s.at[k] = s.clk.Now()
	}
	return s.fakeNotify.SendOnce(ctx, hh, key, kind, msg)
}

func TestEachHouseholdGetsItsDigestAtItsOwnHour(t *testing.T) {
	la, auckland := mustZone(t, "America/Los_Angeles"), mustZone(t, "Pacific/Auckland")
	start := time.Date(2027, 3, 10, 0, 0, 0, 0, time.UTC)
	end := time.Date(2027, 4, 10, 0, 0, 0, 0, time.UTC)

	acquired := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	plantA := plantRow(uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001"), acquired)
	plantB := plantRow(uuid.MustParse("bbbbbbbb-0000-0000-0000-000000000001"), acquired)
	frostNight := domain.Date{Year: 2027, Month: time.March, Day: 25}

	clk := &testClock{t: start}
	n := &stampedNotify{fakeNotify: newFakeNotify(), clk: clk, at: map[sendKey]time.Time{}}
	loop := New(Loop{
		Clock:      clk,
		Households: &fakeHouseholds{list: []domain.Household{household(hhA, la, 20), household(hhB, auckland, 7)}},
		Weather:    &fakeWeather{series: care.EnvSeries{Days: []care.DayEnv{{Date: frostNight, TMinC: -1}}}},
		Plants:     &fakePlants{byHH: map[domain.HouseholdID][]store.PlantWithSpecies{hhA: {plantA}, hhB: {plantB}}},
		Events:     &fakeEvents{},
		Notify:     n,
		Log:        discardLog(),
	})
	for ; clk.Now().Before(end); clk.add(30 * time.Minute) {
		loop.Tick(context.Background())
	}

	for _, tc := range []struct {
		hh    domain.HouseholdID
		zone  *time.Location
		hour  int
		plant uuid.UUID
	}{
		{hhA, la, 20, plantA.Plant.ID},
		{hhB, auckland, 7, plantB.Plant.ID},
	} {
		var want []string
		for day := 8; day <= 45; day++ { // from 8 March, normalised by time.Date
			due := time.Date(2027, time.March, day, tc.hour, 0, 0, 0, tc.zone)
			endOfDay := time.Date(2027, time.March, day+1, 0, 0, 0, 0, tc.zone)
			if !endOfDay.After(start) || !due.Before(end) {
				continue
			}
			if due.Before(start) {
				due = start // the first tick finds the hour already past
			}
			key := "digest:" + due.In(tc.zone).Format("2006-01-02")
			want = append(want, key)
			if got := n.at[sendKey{hh: tc.hh, key: key}]; !got.Equal(due) {
				t.Errorf("%s %s sent at %s, want %s", tc.zone, key, got.In(tc.zone), due)
			}
		}
		if got := n.keys(tc.hh, "digest:"); !slices.Equal(got, want) {
			t.Errorf("%s digests = %v, want %v", tc.zone, got, want)
		}
		wantFrost := []string{"frost:" + tc.plant.String() + ":" + frostNight.String()}
		if got := n.keys(tc.hh, "frost:"); !slices.Equal(got, wantFrost) {
			t.Errorf("%s frost = %v, want %v", tc.zone, got, wantFrost)
		}
	}
}

func TestAChangedSettingTakesEffectOnTheNextTick(t *testing.T) {
	loc := london(t)
	hhs := households(loc, hhA)
	clk := &testClock{t: time.Date(2026, 3, 20, 8, 0, 0, 0, loc)}
	n := newFakeNotify()
	loop := New(Loop{
		Clock: clk, Households: hhs, Notify: n, Events: &fakeEvents{}, Log: discardLog(),
		Plants: plantsIn(hhA, plantRow(uuid.New(), time.Date(2026, 3, 1, 12, 0, 0, 0, loc))),
	})
	steps := []struct {
		name string
		do   func()
		want []string
	}{
		{"08:00, hour 9", func() {}, nil},
		{"hour moved to 8", func() { hhs.list[0].Settings.DigestHour = 8 }, []string{"digest:2026-03-20"}},
		{"hour moved to 10, and reached", func() {
			hhs.list[0].Settings.DigestHour = 10
			clk.add(2 * time.Hour)
		}, []string{"digest:2026-03-20"}},
		{"zone moved to where it is already tomorrow", func() {
			clk.set(time.Date(2026, 3, 20, 22, 0, 0, 0, time.UTC))
			hhs.list[0].Settings.Zone = mustZone(t, "Pacific/Auckland")
		}, []string{"digest:2026-03-20", "digest:2026-03-21"}},
		{"and back", func() { hhs.list[0].Settings.Zone = loc }, []string{"digest:2026-03-20", "digest:2026-03-21"}},
		{"London reaches the date already sent", func() { clk.set(time.Date(2026, 3, 21, 11, 0, 0, 0, loc)) },
			[]string{"digest:2026-03-20", "digest:2026-03-21"}},
	}
	for _, s := range steps {
		s.do()
		loop.Tick(context.Background())
		if got := n.digestSent(hhA); !slices.Equal(got, s.want) {
			t.Fatalf("%s: digests = %v, want %v", s.name, got, s.want)
		}
	}
}

// steppingClock moves on at every reading, as a slow tick does.
type steppingClock struct {
	t    time.Time
	step time.Duration
}

func (c *steppingClock) Now() time.Time {
	now := c.t
	c.t = c.t.Add(c.step)
	return now
}

func TestATickThatCrossesMidnightDoesNotSendTomorrowsDigest(t *testing.T) {
	n := newFakeNotify()
	New(Loop{
		Clock:      &steppingClock{t: time.Date(2026, 3, 20, 23, 59, 30, 0, time.UTC), step: 20 * time.Second},
		Households: households(time.UTC, hhA, hhB),
		Plants:     &fakePlants{}, Events: &fakeEvents{}, Notify: n, Log: discardLog(),
	}).Tick(context.Background())
	for _, hh := range []domain.HouseholdID{hhA, hhB} {
		if n.has(hh, "digest:2026-03-21") {
			t.Errorf("%s got the next day's digest before its hour", hh)
		}
	}
}

func TestWeatherIsRefreshedOncePerLocation(t *testing.T) {
	const hhCID = "0c000000-0000-0000-0000-00000000000c"
	hhC := domain.HouseholdID(uuid.MustParse(hhCID))
	hhs := households(time.UTC, hhA, hhB, hhC)
	elsewhere := domain.Coordinates{Lat: 3, Lon: 4}
	hhs.list[2].Settings.Coordinates = &elsewhere
	wx := &fakeWeather{failAt: map[string]error{testLocation.Key(): errors.New("open-meteo down")}}
	log, buf := captureLog()
	New(Loop{
		Clock:          &testClock{t: time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)},
		WeatherEnabled: true, WAge: fakeAge{}, Weather: wx, Households: hhs, Log: log,
	}).Tick(context.Background())

	if want := []domain.Coordinates{testLocation, elsewhere}; !slices.Equal(wx.refreshed, want) {
		t.Errorf("refreshed %d times, want the shared location once and then the other", len(wx.refreshed))
	}
	if got := buf.failures(t, hhA); !slices.Equal(got, []string{"weather"}) {
		t.Errorf("failures = %v, want the weather once", got)
	}
	for _, rec := range buf.records(t) {
		for k, v := range rec {
			if s, ok := v.(string); ok && strings.Contains(s, testLocation.Key()) {
				t.Errorf("the log names a location in %q", k)
			}
		}
	}
}

func TestAHouseholdWithNoLocationGetsItsDigestAndNoWeather(t *testing.T) {
	hhs := households(time.UTC, hhA)
	hhs.list[0].Settings.Coordinates = nil
	now := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	wx := &fakeWeather{series: care.EnvSeries{Days: []care.DayEnv{
		{Date: domain.Date{Year: 2026, Month: time.March, Day: 21}, TMinC: -9, TMaxC: 40},
	}}}
	n := newFakeNotify()
	New(Loop{
		Clock: &testClock{t: now}, WeatherEnabled: true, WAge: fakeAge{}, Weather: wx,
		Households: hhs, Events: &fakeEvents{}, Notify: n, Log: discardLog(),
		Plants: plantsIn(hhA, plantRow(uuid.New(), now.AddDate(0, 0, -19))),
	}).Tick(context.Background())
	if got := n.keys(hhA, ""); !slices.Equal(got, []string{"digest:2026-03-20"}) {
		t.Errorf("sent %v, want only the digest", got)
	}
	if wx.refreshN != 0 {
		t.Errorf("weather refreshed %d times without a location", wx.refreshN)
	}
}

func TestWeatherStaleGoesToTheHouseholdsAtThatLocation(t *testing.T) {
	now := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	const key = "ops:weather_stale:2026-03-20"
	tests := []struct {
		name          string
		fetched       time.Time
		settingsSaved time.Time
		want          bool
	}{
		{"fetched today", now.Add(-23 * time.Hour), now.AddDate(0, -1, 0), false},
		{"fetched yesterday", now.Add(-25 * time.Hour), now.Add(-time.Minute), true},
		{"never fetched, location just entered", time.Time{}, now.Add(-time.Minute), false},
		{"never fetched for a day", time.Time{}, now.Add(-25 * time.Hour), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hhs := households(time.UTC, hhA, hhB)
			elsewhere := domain.Coordinates{Lat: 3, Lon: 4}
			hhs.list[0].Settings.UpdatedAt = tc.settingsSaved
			hhs.list[1].Settings.Coordinates = &elsewhere
			n := newFakeNotify()
			New(Loop{
				Clock: &testClock{t: now}, WeatherEnabled: true, Weather: &fakeWeather{},
				WAge:       ageByKey{testLocation.Key(): tc.fetched, elsewhere.Key(): now},
				Households: hhs, Plants: &fakePlants{}, Events: &fakeEvents{}, Notify: n, Log: discardLog(),
			}).Tick(context.Background())
			if got := n.has(hhA, key); got != tc.want {
				t.Errorf("alerted = %v, want %v", got, tc.want)
			}
			if n.has(hhB, key) {
				t.Error("the household at the fresh location was alerted")
			}
		})
	}
}

type ageByKey map[string]time.Time

func (a ageByKey) LastFetchedAt(_ context.Context, key string) (time.Time, error) { return a[key], nil }

func TestAPartialHouseholdListIsStillServed(t *testing.T) {
	hhs := households(time.UTC, hhA)
	hhs.err = errors.New("household b: unknown time zone")
	n := newFakeNotify()
	New(Loop{
		Clock:      &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)},
		Households: hhs, Plants: &fakePlants{}, Events: &fakeEvents{}, Notify: n, Log: discardLog(),
	}).Tick(context.Background())
	if !n.has(hhA, "digest:2026-03-20") {
		t.Error("the readable household was not served")
	}
}

func TestTheSweepFollowsTheUTCMinute(t *testing.T) {
	// 10:00 UTC is 15:30 in India, 10:30 UTC is 16:00.
	kolkata := mustZone(t, "Asia/Kolkata")
	for minute, want := range map[int]int{0: 1, 30: 0} {
		sweep := &fakeSweep{}
		New(Loop{
			Clock:      &testClock{t: time.Date(2026, 3, 20, 10, minute, 0, 0, time.UTC).In(kolkata)},
			Households: households(kolkata, hhA), Sweep: sweep, Log: discardLog(),
		}).Tick(context.Background())
		if sweep.n != want {
			t.Errorf("sweeps at 10:%02d UTC = %d, want %d", minute, sweep.n, want)
		}
	}
}
