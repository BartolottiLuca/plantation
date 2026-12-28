package scheduler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/climate/tado"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

func london(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func plantRow(id uuid.UUID, acquired time.Time) store.PlantWithSpecies {
	return testPlant(id, acquired)
}

func digestKeys(from, to domain.Date) []string {
	var out []string
	for d := from; !to.Before(d); d = d.AddDays(1) {
		out = append(out, "digest:"+d.String())
	}
	return out
}

func TestThirtyDaysOneDigestPerActionableDayAndOneFrost(t *testing.T) {
	loc := london(t)
	clk := &testClock{t: time.Date(2026, 3, 20, 8, 0, 0, 0, loc)}
	alice := plantRow(uuid.MustParse("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa"), time.Date(2026, 3, 20, 12, 0, 0, 0, loc))
	bob := plantRow(uuid.MustParse("abababab-abab-abab-abab-abababababab"), time.Date(2026, 3, 23, 12, 0, 0, 0, loc))
	bob.Plant.Name = "Bob"
	n := newFakeNotify()
	wx := &fakeWeather{series: care.EnvSeries{Days: []care.DayEnv{{
		Date:     domain.Date{Year: 2026, Month: time.March, Day: 25},
		TMinC:    -1,
		Observed: false,
	}}}}

	loop := New(Loop{
		Clock:      clk,
		BaseURL:    "https://plantation.example.invalid",
		Lock:       AlwaysLock{},
		Households: households(loc, hhA, hhB),
		Weather:    wx,
		Plants: &fakePlants{byHH: map[domain.HouseholdID][]store.PlantWithSpecies{
			hhA: {alice},
			hhB: {bob},
		}},
		Events: &fakeEvents{},
		Notify: n,
		Log:    discardLog(),
	})

	end := time.Date(2026, 4, 18, 23, 0, 0, 0, loc)
	for !clk.Now().After(end) {
		loop.Tick(context.Background())
		clk.add(time.Hour)
	}

	first := domain.Date{Year: 2026, Month: time.March, Day: 20}
	last := domain.Date{Year: 2026, Month: time.April, Day: 18}
	tests := []struct {
		name        string
		hh          domain.HouseholdID
		plant       store.PlantWithSpecies
		other       store.PlantWithSpecies
		firstDigest domain.Date
	}{
		{"A, acquired 20 Mar", hhA, alice, bob, domain.Date{Year: 2026, Month: time.March, Day: 27}},
		{"B, acquired 23 Mar", hhB, bob, alice, domain.Date{Year: 2026, Month: time.March, Day: 30}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			want := digestKeys(tc.firstDigest, last)
			if got := n.digestSent(tc.hh); !slices.Equal(got, want) {
				t.Fatalf("digests = %v, want one each day %s..%s", got, tc.firstDigest, last)
			}
			for _, key := range digestKeys(first, tc.firstDigest.AddDays(-1)) {
				if kind := n.kindOf(tc.hh, key); kind != "skipped" {
					t.Errorf("%s kind = %q, want an empty day recorded as skipped", key, kind)
				}
			}

			wantFrost := []string{"frost:" + tc.plant.Plant.ID.String() + ":2026-03-25"}
			if got := n.keys(tc.hh, "frost:"); !slices.Equal(got, wantFrost) {
				t.Fatalf("frost keys = %v, want exactly %v", got, wantFrost)
			}

			body := n.bodyOf(tc.hh, "digest:"+last.String()).Description
			if !strings.Contains(body, tc.plant.Plant.Name) || strings.Contains(body, tc.other.Plant.Name) {
				t.Errorf("digest names the wrong household's plants:\n%s", body)
			}
		})
	}
	if !n.has(hhA, "digest:2026-03-29") {
		t.Fatal("missing digest on DST transition day 2026-03-29")
	}
}

func TestOneHouseholdsFailedPlantReadDoesNotCostAnotherItsDigest(t *testing.T) {
	loc := london(t)
	acquired := time.Date(2026, 3, 13, 12, 0, 0, 0, loc)
	n := newFakeNotify()
	log, buf := captureLog()
	loop := New(Loop{
		Clock:      &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		BaseURL:    "https://x.invalid",
		Households: households(loc, hhA, hhB),
		Plants: &fakePlants{
			byHH: map[domain.HouseholdID][]store.PlantWithSpecies{
				hhB: {plantRow(uuid.MustParse("bbbbbbbb-0000-0000-0000-000000000001"), acquired)},
			},
			fail: map[domain.HouseholdID]error{hhA: errors.New("plants table unreachable")},
		},
		Events: &fakeEvents{},
		Notify: n,
		Log:    log,
	})
	for range 3 {
		loop.Tick(context.Background())
	}

	if got := n.digestSent(hhB); !slices.Equal(got, []string{"digest:2026-03-20"}) {
		t.Fatalf("B digests = %v, want today's", got)
	}
	if got := n.keys(hhA, "digest:"); len(got) != 0 {
		t.Errorf("A recorded %v without reading its plants", got)
	}
	if got := buf.failures(t, hhA); !slices.Equal(got, []string{"digest", "digest", "digest"}) {
		t.Errorf("A failures logged = %v, want the digest once per tick", got)
	}
	if got := buf.failures(t, hhB); len(got) != 0 {
		t.Errorf("B failures logged = %v, want none", got)
	}
}

func TestOneHouseholdsFailedTadoRefreshDoesNotCostAnotherItsDigest(t *testing.T) {
	loc := london(t)
	acquired := time.Date(2026, 3, 13, 12, 0, 0, 0, loc)
	n := newFakeNotify()
	log, buf := captureLog()
	auth := &fakeAuth{fail: map[domain.HouseholdID]error{hhA: errors.New("tado token endpoint: 503")}}
	samp := &fakeSampler{fail: map[domain.HouseholdID]error{hhA: errors.New("tado rooms: 503")}}
	loop := New(Loop{
		Clock:       &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		BaseURL:     "https://x.invalid",
		TadoEnabled: true,
		Households:  households(loc, hhA, hhB),
		Sampler:     samp,
		Token:       linkedTokens(hhA, hhB),
		Auth:        auth,
		Plants: &fakePlants{byHH: map[domain.HouseholdID][]store.PlantWithSpecies{
			hhA: {plantRow(uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001"), acquired)},
			hhB: {plantRow(uuid.MustParse("bbbbbbbb-0000-0000-0000-000000000001"), acquired)},
		}},
		Events: &fakeEvents{},
		Notify: n,
		Log:    log,
	})
	loop.Tick(context.Background())

	for _, hh := range []domain.HouseholdID{hhA, hhB} {
		if got := n.digestSent(hh); !slices.Equal(got, []string{"digest:2026-03-20"}) {
			t.Errorf("%s digests = %v, want today's", hh, got)
		}
	}
	if !slices.Equal(auth.calls, []domain.HouseholdID{hhA, hhB}) {
		t.Errorf("refresh calls = %v, want A then B", auth.calls)
	}
	if got := buf.failures(t, hhA); !slices.Equal(got, []string{"tado_sample", "tado_token"}) {
		t.Errorf("A failures logged = %v, want tado_sample and tado_token", got)
	}
	if got := buf.failures(t, hhB); len(got) != 0 {
		t.Errorf("B failures logged = %v, want none", got)
	}
}

func TestLostTadoTokenRaisesOpsForThatHouseholdOnly(t *testing.T) {
	loc := london(t)
	n := newFakeNotify()
	loop := New(Loop{
		Clock:       &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		TadoEnabled: true,
		Households:  households(loc, hhA, hhB),
		Sampler:     &fakeSampler{},
		Token:       linkedTokens(hhA, hhB),
		Auth: &fakeAuth{fail: map[domain.HouseholdID]error{
			hhA: fmt.Errorf("%w: commit failed", tado.ErrTokenLost),
		}},
		Plants: &fakePlants{},
		Events: &fakeEvents{},
		Notify: n,
		Log:    discardLog(),
	})
	loop.Tick(context.Background())

	const key = "ops:tado_token_lost:2026-03-20"
	if kind := n.kindOf(hhA, key); kind != "ops" {
		t.Fatalf("A %s kind = %q, want ops", key, kind)
	}
	if n.has(hhB, key) {
		t.Fatalf("B got A's lost-token alert")
	}
}

func TestTokenRefreshOnlyForLinkedHouseholds(t *testing.T) {
	tests := []struct {
		state string
		want  bool
	}{
		{store.TadoLinked, true},
		{store.TadoUnlinked, false},
		{store.TadoNeedsReauth, false},
	}
	for _, tc := range tests {
		t.Run(tc.state, func(t *testing.T) {
			auth := &fakeAuth{}
			loop := New(Loop{
				Clock:       &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)},
				TadoEnabled: true,
				Token:       &fakeTokens{byHH: map[domain.HouseholdID]store.TadoToken{hhA: {State: tc.state}}},
				Auth:        auth,
				Log:         discardLog(),
			})
			if err := loop.refreshToken(context.Background(), household(hhA, time.UTC, 9)); err != nil {
				t.Fatal(err)
			}
			if got := len(auth.calls) == 1; got != tc.want {
				t.Fatalf("refreshed = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSharedActivitiesRunOncePerTickWithTwoHouseholds(t *testing.T) {
	loc := london(t)
	hhs := households(loc, hhA, hhB)
	wx := &fakeWeather{}
	samp := &fakeSampler{}
	sweep := &fakeSweep{}
	retain := &fakeRetain{}
	loop := New(Loop{
		Clock:          &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		WeatherEnabled: true,
		TadoEnabled:    true,
		Households:     hhs,
		Weather:        wx,
		Sampler:        samp,
		Plants:         &fakePlants{},
		Events:         &fakeEvents{},
		Notify:         newFakeNotify(),
		Sweep:          sweep,
		Retain:         retain,
		Log:            discardLog(),
	})
	loop.Tick(context.Background())

	counts := map[string]int{
		"household list":  hhs.calls,
		"weather refresh": wx.refreshN,
		"outbox sweep":    sweep.n,
		"purge":           retain.n,
	}
	for name, got := range counts {
		if got != 1 {
			t.Errorf("%s ran %d times, want once", name, got)
		}
	}
	if !slices.Equal(samp.calls, []domain.HouseholdID{hhA, hhB}) {
		t.Errorf("tado samples = %v, want A then B, oldest first", samp.calls)
	}
}

func TestHouseholdListFailureRunsOnlySharedActivities(t *testing.T) {
	loc := london(t)
	acquired := time.Date(2026, 3, 13, 12, 0, 0, 0, loc)
	hhs := &fakeHouseholds{err: errors.New("households table unreachable")}
	wx := &fakeWeather{}
	samp := &fakeSampler{}
	sweep := &fakeSweep{}
	retain := &fakeRetain{}
	n := newFakeNotify()
	loop := New(Loop{
		Clock:          &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		WeatherEnabled: true,
		TadoEnabled:    true,
		Households:     hhs,
		Weather:        wx,
		Sampler:        samp,
		Plants:         plantsIn(hhA, plantRow(uuid.MustParse("aaaaaaaa-0000-0000-0000-000000000001"), acquired)),
		Events:         &fakeEvents{},
		Notify:         n,
		Sweep:          sweep,
		Retain:         retain,
		Log:            discardLog(),
	})
	loop.Tick(context.Background())

	if wx.refreshN != 0 || sweep.n != 1 || retain.n != 1 {
		t.Errorf("weather %d, sweep %d, purge %d; want no weather and 1 of the others", wx.refreshN, sweep.n, retain.n)
	}
	if len(samp.calls) != 0 || len(n.keys(hhA, "")) != 0 {
		t.Fatalf("scoped work ran without a household list: samples %v, sends %v", samp.calls, n.keys(hhA, ""))
	}

	hhs.list, hhs.err = households(loc, hhA).list, nil
	loop.Tick(context.Background())
	if got := n.digestSent(hhA); !slices.Equal(got, []string{"digest:2026-03-20"}) {
		t.Fatalf("digest on the next tick = %v, want today's", got)
	}
}

func TestPlantEnvReadsTheHouseholdsOwnRoomClimate(t *testing.T) {
	now := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	day := domain.Date{Year: 2026, Month: time.March, Day: 19}
	room := uuid.New()
	cl := &fakeClimate{
		means: map[roomKey][]store.ClimateDailyMean{
			{hh: hhA, room: room}: {{Date: day, TempC: 15, HumidityPct: 40}},
			{hh: hhB, room: room}: {{Date: day, TempC: 24, HumidityPct: 60}},
		},
		latest: map[roomKey]store.ClimateSample{
			{hh: hhB, room: room}: {RoomID: room, ObservedAt: now.Add(-10 * time.Minute)},
		},
	}
	tado := domain.Room{ID: room, Source: domain.RoomTado}
	loop := New(Loop{Clock: &testClock{t: now}, Climate: cl, Rooms: fakeRooms{hhA: {tado}, hhB: {tado}}, Log: discardLog()})
	plant := domain.Plant{Location: domain.Indoor, RoomID: &room}

	tests := []struct {
		hh        domain.HouseholdID
		wantTempC float64
		wantStale bool
	}{
		{hhA, 15, true},
		{hhB, 24, false},
	}
	for _, tc := range tests {
		env := loop.PlantEnv(context.Background(), household(tc.hh, time.UTC, 9), plant, domain.Species{})
		if len(env.Indoor) != 1 || env.Indoor[0].TempC != tc.wantTempC {
			t.Errorf("%s indoor = %+v, want its own room at %.0f °C", tc.hh, env.Indoor, tc.wantTempC)
		}
		if env.IndoorDataStale != tc.wantStale {
			t.Errorf("%s stale = %v, want %v", tc.hh, env.IndoorDataStale, tc.wantStale)
		}
	}
}

func TestAPresetRoomIsWhatItsHouseholdSaysAndNeverStale(t *testing.T) {
	room := domain.Room{ID: uuid.New(), Source: domain.RoomPreset, Preset: &domain.Preset{TempC: 23, HumidityPct: 35}}
	loop := New(Loop{
		Clock: &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)}, Climate: &fakeClimate{},
		Rooms: fakeRooms{hhA: {room}}, Log: discardLog(),
	})
	plant := domain.Plant{Location: domain.Indoor, RoomID: &room.ID}

	env := loop.PlantEnv(context.Background(), household(hhA, time.UTC, 9), plant, domain.Species{})
	if env.IndoorPreset == nil || *env.IndoorPreset != *room.Preset || env.IndoorDataStale {
		t.Errorf("preset = %v, stale = %v; want what the room says, not stale", env.IndoorPreset, env.IndoorDataStale)
	}
	env = loop.PlantEnv(context.Background(), household(hhB, time.UTC, 9), plant, domain.Species{})
	if env.IndoorPreset != nil || !env.IndoorDataStale {
		t.Errorf("another household's room gave %v, stale = %v", env.IndoorPreset, env.IndoorDataStale)
	}
}

func TestTadoIsSampledForRoomsInUseOnly(t *testing.T) {
	now := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	hall, attic := domain.Room{ID: uuid.New()}, domain.Room{ID: uuid.New()}
	at := func(age time.Duration, rooms ...domain.Room) map[roomKey]store.ClimateSample {
		out := map[roomKey]store.ClimateSample{}
		for _, r := range rooms {
			out[roomKey{hh: hhA, room: r.ID}] = store.ClimateSample{RoomID: r.ID, ObservedAt: now.Add(-age)}
		}
		return out
	}
	tests := []struct {
		name   string
		inUse  []domain.Room
		latest map[roomKey]store.ClimateSample
		want   bool
	}{
		{name: "none in use", latest: at(48*time.Hour, hall)},
		{name: "never sampled", inUse: []domain.Room{hall}, want: true},
		{name: "sampled just now", inUse: []domain.Room{hall}, latest: at(10*time.Minute, hall)},
		{name: "sampled a while ago", inUse: []domain.Room{hall}, latest: at(31*time.Minute, hall), want: true},
		// A Tado room whose sensor is dead would otherwise be asked for every tick.
		{name: "one of two is dead", inUse: []domain.Room{hall, attic}, latest: at(10*time.Minute, hall)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			loop := New(Loop{
				Clock: &testClock{t: now}, Log: discardLog(),
				Climate: &fakeClimate{latest: tc.latest}, Rooms: fakeRooms{hhA: tc.inUse},
			})
			got, err := loop.sampleDue(context.Background(), household(hhA, time.UTC, 9))
			if err != nil || got != tc.want {
				t.Errorf("sampleDue = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestFrostAlertsAggregateNightsAndChooseProtection(t *testing.T) {
	today := domain.Date{Year: 2026, Month: time.September, Day: 18}
	firstNight := domain.Date{Year: 2026, Month: time.September, Day: 20}
	secondNight := domain.Date{Year: 2026, Month: time.September, Day: 21}
	wx := &fakeWeather{series: care.EnvSeries{Days: []care.DayEnv{
		{Date: secondNight, TMinC: -8.5},
		{Date: firstNight, TMinC: -6},
	}}}
	n := newFakeNotify()
	loop := New(Loop{
		BaseURL: "https://plantation.example.invalid",
		Weather: wx,
		Notify:  n,
		Log:     discardLog(),
	})

	rows := []store.PlantWithSpecies{
		frostPlant("11111111-1111-1111-1111-111111111111", "Potted fig", false, 12),
		frostPlant("22222222-2222-2222-2222-222222222222", "Ground monstera", true, 12),
		frostPlant("33333333-3333-3333-3333-333333333333", "Protected hydrangea", true, -5),
		frostPlant("44444444-4444-4444-4444-444444444444", "Lifted shrub", true, -3),
	}
	loop.frostAlerts(context.Background(), household(hhA, time.UTC, 9), today, rows)
	loop.frostAlerts(context.Background(), household(hhA, time.UTC, 9), today, rows)

	cases := []struct {
		row        store.PlantWithSpecies
		wantAdvice string
	}{
		{row: rows[0], wantAdvice: "Bring Potted fig indoors"},
		{row: rows[1], wantAdvice: "pot it up and bring it indoors"},
		{row: rows[2], wantAdvice: "Cover Protected hydrangea with horticultural fleece"},
		{row: rows[3], wantAdvice: "pot it up and bring it indoors"},
	}
	if got := n.keys(hhA, "frost:"); len(got) != len(cases) {
		t.Fatalf("frost sends = %v, want %d", got, len(cases))
	}
	for _, tc := range cases {
		key := "frost:" + tc.row.Plant.ID.String() + ":" + firstNight.String()
		if !n.has(hhA, key) {
			t.Errorf("missing earliest-night key %s", key)
			continue
		}
		msg := n.bodyOf(hhA, key)
		for _, want := range []string{firstNight.String(), secondNight.String(), tc.wantAdvice} {
			if !strings.Contains(msg.Description, want) {
				t.Errorf("%s description = %q, missing %q", tc.row.Plant.Name, msg.Description, want)
			}
		}
	}
}

func frostPlant(id, name string, inGround bool, minTempC float64) store.PlantWithSpecies {
	return store.PlantWithSpecies{
		Plant: domain.Plant{
			ID:       uuid.MustParse(id),
			Name:     name,
			Location: domain.Outdoor,
			InGround: inGround,
			Active:   true,
		},
		Species: domain.Species{MinTempC: minTempC, FrostTender: true},
	}
}

func TestRestartAt907Sends920AfterSendDoesNot(t *testing.T) {
	loc := london(t)
	id := uuid.MustParse("bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb")
	acquired := time.Date(2026, 3, 13, 12, 0, 0, 0, loc)
	plants := plantsIn(hhA, plantRow(id, acquired))
	events := &fakeEvents{}
	n := newFakeNotify()

	clk := &testClock{t: time.Date(2026, 3, 20, 9, 7, 0, 0, loc)}
	first := New(Loop{
		Clock: clk, BaseURL: "https://x.invalid",
		Lock: AlwaysLock{}, Households: households(loc, hhA), Plants: plants, Events: events, Notify: n, Log: discardLog(),
	})
	first.Tick(context.Background())
	if len(n.digestSent(hhA)) != 1 {
		t.Fatalf("09:07 digest = %v, want 1", n.digestSent(hhA))
	}

	clk.set(time.Date(2026, 3, 20, 9, 20, 0, 0, loc))
	second := New(Loop{
		Clock: clk, BaseURL: "https://x.invalid",
		Lock: AlwaysLock{}, Households: households(loc, hhA), Plants: plants, Events: events, Notify: n, Log: discardLog(),
	})
	second.Tick(context.Background())
	if len(n.digestSent(hhA)) != 1 {
		t.Fatalf("09:20 resend = %v, want still 1", n.digestSent(hhA))
	}
}

func TestFailuresDoNotStopOtherActivities(t *testing.T) {
	loc := london(t)
	id := uuid.MustParse("cccccccc-cccc-cccc-cccc-cccccccccccc")
	acquired := time.Date(2026, 3, 13, 12, 0, 0, 0, loc)
	n := newFakeNotify()
	wx := &fakeWeather{err: errors.New("open-meteo down")}
	samp := &fakeSampler{fail: map[domain.HouseholdID]error{hhA: errors.New("tado down")}}
	sweep := &fakeSweep{err: errors.New("sweep failed")}
	retain := &fakeRetain{err: errors.New("purge failed")}

	loop := New(Loop{
		Clock:          &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		BaseURL:        "https://x.invalid",
		WeatherEnabled: true,
		TadoEnabled:    true,
		Lock:           AlwaysLock{},
		Households:     households(loc, hhA),
		Weather:        wx,
		WAge:           fakeAge{},
		Sampler:        samp,
		Plants:         plantsIn(hhA, plantRow(id, acquired)),
		Events:         &fakeEvents{},
		Notify:         n,
		Sweep:          sweep,
		Retain:         retain,
		Log:            discardLog(),
	})
	loop.Tick(context.Background())

	if wx.refreshN != 1 {
		t.Errorf("weather refresh attempts = %d, want 1", wx.refreshN)
	}
	if len(samp.calls) != 1 {
		t.Errorf("tado sample attempts = %d, want 1", len(samp.calls))
	}
	if retain.n != 1 {
		t.Errorf("purge attempts = %d, want 1", retain.n)
	}
	if len(n.digestSent(hhA)) != 1 {
		t.Fatalf("digest still sent after provider failures, got %v", n.digestSent(hhA))
	}
}

func TestDatabaseListFailureLeavesLoopRunning(t *testing.T) {
	loc := london(t)
	n := newFakeNotify()
	wx := &fakeWeather{}
	loop := New(Loop{
		Clock:          &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		WeatherEnabled: true,
		Lock:           AlwaysLock{},
		Households:     households(loc, hhA),
		Weather:        wx,
		WAge:           fakeAge{},
		Plants:         &fakePlants{fail: map[domain.HouseholdID]error{hhA: errors.New("db down")}},
		Events:         &fakeEvents{},
		Notify:         n,
		Log:            discardLog(),
	})
	loop.Tick(context.Background())
	if wx.refreshN != 1 {
		t.Errorf("weather refresh = %d, want 1 (db list failed independently)", wx.refreshN)
	}
	if len(n.digestSent(hhA)) != 0 {
		t.Errorf("digest = %v, want none", n.digestSent(hhA))
	}
	loop.Tick(context.Background())
}

func TestLockNotHeldDoesNotTick(t *testing.T) {
	loc := london(t)
	n := newFakeNotify()
	loop := New(Loop{
		Clock:      &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		Lock:       NeverLock{},
		Households: households(loc, hhA),
		Plants:     plantsIn(hhA, plantRow(uuid.Nil, time.Time{})),
		Events:     &fakeEvents{}, Notify: n, Ticker: time.Hour, Log: discardLog(),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	loop.Run(ctx)
	if loop.HoldsLock() {
		t.Fatal("HoldsLock true")
	}
	if len(n.keys(hhA, "")) != 0 {
		t.Fatalf("sent without lock: %v", n.keys(hhA, ""))
	}
}

func TestWeatherFreshnessSkipsRefresh(t *testing.T) {
	loc := london(t)
	now := time.Date(2026, 3, 20, 10, 0, 0, 0, loc)
	wx := &fakeWeather{}
	loop := New(Loop{
		Clock:          &testClock{t: now},
		WeatherEnabled: true,
		Weather:        wx,
		WAge:           fakeAge{at: now.Add(-20 * time.Minute)},
		Log:            discardLog(),
	})
	if err := loop.refreshWeather(context.Background(), household(hhA, loc, 9)); err != nil {
		t.Fatal(err)
	}
	if wx.refreshN != 0 {
		t.Fatalf("refreshN = %d, want 0", wx.refreshN)
	}
}

func TestTadoNeedsReauthOps(t *testing.T) {
	loc := london(t)
	n := newFakeNotify()
	loop := New(Loop{
		Clock:       &testClock{t: time.Date(2026, 3, 20, 10, 0, 0, 0, loc)},
		TadoEnabled: true,
		Households:  households(loc, hhA, hhB),
		Sampler: &fakeSampler{status: map[domain.HouseholdID]climate.LinkStatus{
			hhA: {State: climate.StateNeedsReauth},
			hhB: {State: climate.StateLinked},
		}},
		Plants: &fakePlants{},
		Events: &fakeEvents{},
		Notify: n,
		Log:    discardLog(),
	})
	loop.Tick(context.Background())
	const key = "ops:tado_needs_reauth:2026-03-20"
	if !n.has(hhA, key) {
		t.Fatalf("missing needs_reauth ops for A, sent %v", n.keys(hhA, ""))
	}
	if n.has(hhB, key) {
		t.Fatal("B got A's needs_reauth ops")
	}
}

func TestEmptyDayRecordsSkippedDigest(t *testing.T) {
	loc := london(t)
	id := uuid.MustParse("dddddddd-dddd-dddd-dddd-dddddddddddd")
	acquired := time.Date(2026, 3, 20, 12, 0, 0, 0, loc)
	n := newFakeNotify()
	loop := New(Loop{
		Clock:      &testClock{t: time.Date(2026, 3, 21, 10, 0, 0, 0, loc)},
		BaseURL:    "https://x.invalid",
		Households: households(loc, hhA),
		Plants:     plantsIn(hhA, plantRow(id, acquired)),
		Events:     &fakeEvents{},
		Notify:     n,
		Log:        discardLog(),
	})
	loop.Tick(context.Background())
	if len(n.digestSent(hhA)) != 0 {
		t.Fatalf("non-empty digest on a quiet day: %v", n.digestSent(hhA))
	}
	if !n.has(hhA, "digest:2026-03-21") {
		t.Fatal("quiet day must still record digest:today as skipped")
	}
}

func TestPurgeTelemetryCutoffIsSixMonths(t *testing.T) {
	loc := london(t)
	now := time.Date(2026, 9, 18, 12, 0, 0, 0, loc)
	retain := &fakeRetain{}
	loop := New(Loop{
		Clock:      &testClock{t: now},
		Households: households(loc, hhA),
		Retain:     retain,
		Log:        discardLog(),
	})
	loop.Tick(context.Background())
	if retain.n != 1 {
		t.Fatalf("purge n = %d, want 1", retain.n)
	}
	want := now.UTC().AddDate(0, -6, 0)
	if !retain.before.Equal(want) {
		t.Fatalf("cutoff = %s, want %s", retain.before, want)
	}
}
