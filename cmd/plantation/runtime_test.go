package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BartolottiLuca/plantation/internal/config"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/BartolottiLuca/plantation/internal/weather"
)

const seedWebhook = "https://discord.com/api/webhooks/123/seed-token"

// owner is an ordinary role, as the app's is in production: row-level security
// does not bind the superuser PLANTATION_TEST_DSN usually names (SPEC §17).
const owner = "plantation_cmd_test"

// ownDatabase creates a database next to PLANTATION_TEST_DSN's, returns a pool
// and a DSN that use it as its owner, and drops it afterwards.
func ownDatabase(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PLANTATION_TEST_DSN"))
	if dsn == "" {
		t.Skip("PLANTATION_TEST_DSN unset")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(ctx) })
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := "plantation_cmd_" + hex.EncodeToString(suffix) + "_test"
	if _, err := admin.Exec(ctx, `DO $$ BEGIN CREATE ROLE `+owner+`;
		EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+owner); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("dropping %s: %v", name, err)
		}
	})
	own := dsn + " dbname=" + name + " role=" + owner
	if u, err := url.Parse(dsn); err == nil && u.Scheme != "" {
		q := u.Query()
		q.Set("role", owner)
		u.Path, u.RawQuery = "/"+name, q.Encode()
		own = u.String()
	}
	pool, err := store.Open(ctx, own, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, own
}

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func testSeeds(t *testing.T, tz string, hour int, lat, lon float64, webhook string) config.Seeds {
	return config.Seeds{
		Zone: zone(t, tz), DigestHour: hour, Latitude: &lat, Longitude: &lon, DiscordWebhook: webhook,
		Set: []string{"PLANTATION_TZ", "PLANTATION_LATITUDE", "PLANTATION_LONGITUDE", "PLANTATION_DISCORD_WEBHOOK_URL"},
	}
}

func TestPrepareDatabaseImportsTheSeedsOnce(t *testing.T) {
	pool, _ := ownDatabase(t)
	ctx := context.Background()
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	households, targets := store.NewHouseholdRepo(pool), store.NewNotificationTargetRepo(pool)

	if err := prepareDatabase(ctx, pool, config.Seeds{DigestHour: 9}, log); err == nil || !strings.Contains(err.Error(), "PLANTATION_TZ") {
		t.Fatalf("with no seeds: err = %v, want one that names PLANTATION_TZ", err)
	}
	bad := testSeeds(t, "Pacific/Auckland", 7, 0, 12.3456, "https://example.org/api/webhooks/123/seed-token")
	if err := prepareDatabase(ctx, pool, bad, log); err == nil || strings.Contains(err.Error(), "seed-token") {
		t.Fatalf("with a webhook elsewhere: err = %v, want one that does not quote it", err)
	}

	first := testSeeds(t, "Pacific/Auckland", 7, 0, 12.3456, seedWebhook)
	for _, boot := range []struct {
		name  string
		seeds config.Seeds
	}{
		{"first boot", first},
		{"seeds changed", testSeeds(t, "Europe/London", 20, 1, 1, "https://discord.com/api/webhooks/9/other")},
		{"seeds changed to something invalid", testSeeds(t, "Europe/London", 20, 1, 1, "nonsense")},
		{"seeds unset", config.Seeds{DigestHour: 9}},
	} {
		if err := prepareDatabase(ctx, pool, boot.seeds, log); err != nil {
			t.Fatalf("%s: %v", boot.name, err)
		}
		hh, err := households.Get(ctx, domain.DefaultHouseholdID)
		if err != nil {
			t.Fatalf("%s: %v", boot.name, err)
		}
		got := hh.Settings
		if got.Zone.String() != "Pacific/Auckland" || got.DigestHour != 7 ||
			got.Coordinates == nil || *got.Coordinates != (domain.Coordinates{Lat: 0, Lon: 12.346}) {
			t.Errorf("%s: settings are not the first boot's: %+v", boot.name, got)
		}
		if webhook, err := targets.Webhook(ctx, hh.ID); err != nil || webhook != seedWebhook {
			t.Errorf("%s: webhook is not the first boot's (err %v)", boot.name, err)
		}
	}

	if err := targets.ClearWebhook(ctx, domain.DefaultHouseholdID); err != nil {
		t.Fatal(err)
	}
	if err := prepareDatabase(ctx, pool, first, log); err != nil {
		t.Fatal(err)
	}
	if has, err := targets.HasWebhook(ctx, domain.DefaultHouseholdID); err != nil || has {
		t.Errorf("a removed webhook came back at the next boot (err %v)", err)
	}

	if !strings.Contains(logged.String(), "PLANTATION_LATITUDE") {
		t.Error("the ignored variables were not named in the log")
	}
	for _, secret := range []string{"seed-token", "12.34", "Europe/London"} {
		if strings.Contains(logged.String(), secret) {
			t.Errorf("the log contains the seed value %q", secret)
		}
	}
}

func TestAFreshDatabaseShowsItsSeedsOnTheSettingsPage(t *testing.T) {
	pool, _ := ownDatabase(t)
	log := slog.New(slog.DiscardHandler)
	seeds := config.Seeds{Zone: zone(t, "Europe/London"), DigestHour: 9}
	if err := prepareDatabase(context.Background(), pool, seeds, log); err != nil {
		t.Fatal(err)
	}
	_, ui := newRuntime(pool, config.Config{WeatherEnabled: true, DiscordEnabled: true}, nil, wallClock{}, &weather.NoopWeather{}, log)
	mux := http.NewServeMux()
	ui.Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/settings/household", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d\n%s", rec.Code, rec.Body)
	}
	for _, want := range []string{`value="Europe/London"`, `value="9"`, "No webhook is set"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("the page does not contain %q", want)
		}
	}
}

func TestSendTestDigestWithoutAWebhookExitsOne(t *testing.T) {
	_, dsn := ownDatabase(t)
	t.Setenv("PLANTATION_DATABASE_URL", dsn)
	t.Setenv("PLANTATION_BASE_URL", "http://localhost:8080")
	t.Setenv("PLANTATION_TZ", "Europe/London")
	t.Setenv("PLANTATION_DISCORD_WEBHOOK_URL", "")
	if code := run([]string{"send-test-digest"}); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
}

type fakeForecast struct {
	asked []domain.Coordinates
	fail  domain.Coordinates
}

func (f *fakeForecast) Daily(_ context.Context, at domain.Coordinates, _ int) ([]weather.DailyWeather, error) {
	f.asked = append(f.asked, at)
	if at == f.fail {
		return nil, errors.New("unavailable")
	}
	return nil, nil
}

func TestBackfillCoversEachLocationOnce(t *testing.T) {
	pool, _ := ownDatabase(t)
	ctx := context.Background()
	if err := prepareDatabase(ctx, pool, testSeeds(t, "UTC", 9, 1, 1, ""), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	households := store.NewHouseholdRepo(pool)
	for _, at := range []*domain.Coordinates{{Lat: 2, Lon: 2}, nil, {Lat: 1, Lon: 1}, {Lat: 3, Lon: 3}} {
		if _, err := households.Create(ctx, "x", domain.HouseholdSettings{Zone: time.UTC, Coordinates: at}); err != nil {
			t.Fatal(err)
		}
	}
	f := &fakeForecast{fail: domain.Coordinates{Lat: 2, Lon: 2}}
	done, err := backfillLocations(ctx, pool, f, 30)
	if done != 2 || err == nil {
		t.Errorf("done = %d, err = %v; want 2 and the failed one reported", done, err)
	}
	if want := []domain.Coordinates{{Lat: 1, Lon: 1}, {Lat: 2, Lon: 2}, {Lat: 3, Lon: 3}}; !reflect.DeepEqual(f.asked, want) {
		t.Errorf("asked for %v, want %v", f.asked, want)
	}
}

type tickClock struct{ now time.Time }

func (c *tickClock) Now() time.Time { return c.now }

// message is what one webhook received, with plants by id so that a namesake in
// the other household cannot pass for the right one.
type message struct {
	At       string // UTC
	Title    string
	Overdue  []uuid.UUID
	DueToday []uuid.UUID
	Names    string // for messages that list no ids
}

type discordStub struct {
	*httptest.Server
	mu  sync.Mutex
	got []message
}

var plantLink = regexp.MustCompile(`/plants/([0-9a-f-]{36})\)`)

func newDiscordStub(t *testing.T, clk *tickClock) *discordStub {
	t.Helper()
	d := &discordStub{}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Embeds []struct{ Title, Description string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Embeds) != 1 {
			t.Errorf("not a Discord message: %v", err)
			return
		}
		e := body.Embeds[0]
		m := message{At: clk.now.UTC().Format("2006-01-02 15:04"), Title: e.Title}
		overdue, today, found := strings.Cut(e.Description, "**Due today**")
		if !found {
			overdue, today = e.Description, ""
		}
		m.Overdue, m.DueToday = linkedPlants(overdue), linkedPlants(today)
		if m.Overdue == nil && m.DueToday == nil {
			m.Names = e.Description
		}
		d.mu.Lock()
		d.got = append(d.got, m)
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(d.Close)
	return d
}

func linkedPlants(section string) []uuid.UUID {
	var out []uuid.UUID
	for _, m := range plantLink.FindAllStringSubmatch(section, -1) {
		out = append(out, uuid.MustParse(m[1]))
	}
	return out
}

// openMeteoStub serves 2 mm of ET0 a day everywhere, and rain on one date at
// one latitude. Its days are civil days at the location, as timezone=auto gives.
func openMeteoStub(t *testing.T, clk *tickClock, zones map[string]*time.Location, rainLat, rainDate string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		loc, ok := zones[q.Get("latitude")]
		if !ok || q.Get("timezone") != "auto" {
			t.Errorf("unexpected forecast request for latitude %q, timezone %q", q.Get("latitude"), q.Get("timezone"))
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var past, ahead int
		_, _ = fmt.Sscan(q.Get("past_days"), &past)
		_, _ = fmt.Sscan(q.Get("forecast_days"), &ahead)
		daily := map[string][]any{}
		add := func(k string, v any) { daily[k] = append(daily[k], v) }
		today := domain.TodayIn(clk.now, loc)
		for i := -past; i < ahead; i++ {
			date := today.AddDays(i).String()
			rain, prob := 0.0, 0.0
			if q.Get("latitude") == rainLat && date == rainDate {
				rain, prob = 20, 90
			}
			add("time", date)
			add("et0_fao_evapotranspiration", 2.0)
			add("precipitation_sum", rain)
			add("precipitation_probability_max", prob)
			add("temperature_2m_min", 10.0)
			add("temperature_2m_max", 20.0)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"daily": daily})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTwoHouseholdsTwoClocks is the gate of phase 2 (ROADMAP): two households in
// different timezones, each with the right digest in its own channel. Only the
// clock, Open-Meteo and Discord are fake.
//
// The dates are in the past because the cache stamps a fetch with the
// database's own now(), which must not look older than the test's clock.
func TestTwoHouseholdsTwoClocks(t *testing.T) {
	pool, _ := ownDatabase(t)
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelError}))
	auckland, losAngeles := zone(t, "Pacific/Auckland"), zone(t, "America/Los_Angeles")

	clk := &tickClock{now: time.Date(2026, time.March, 2, 12, 0, 0, 0, time.UTC)}
	end := time.Date(2026, time.March, 6, 12, 0, 0, 0, time.UTC)

	if err := prepareDatabase(ctx, pool, testSeeds(t, auckland.String(), 7, -10, 20, ""), log); err != nil {
		t.Fatal(err)
	}
	a := domain.DefaultHouseholdID
	created, err := store.NewHouseholdRepo(pool).Create(ctx, "B", domain.HouseholdSettings{
		Zone: losAngeles, DigestHour: 20, Coordinates: &domain.Coordinates{Lat: 30, Lon: -40},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := created.ID

	discordA, discordB := newDiscordStub(t, clk), newDiscordStub(t, clk)
	targets := store.NewNotificationTargetRepo(pool)
	for hh, d := range map[domain.HouseholdID]*discordStub{a: discordA, b: discordB} {
		if err := targets.SetWebhook(ctx, hh, d.URL); err != nil {
			t.Fatal(err)
		}
	}

	speciesRepo := store.NewSpeciesRepo(pool)
	herb := domain.Species{
		Slug: "herb", CommonName: "Herb", ScientificName: "Herba", Kc: 1, Substrate: domain.Peat, MAD: 0.5,
		BaseIntervalDays: 3, MinIntervalDays: 3, MaxIntervalDays: 3, DormancyFactor: 1, MinTempC: -5,
	}
	tree := herb
	tree.Slug, tree.CommonName, tree.ScientificName = "tree", "Tree", "Arbor"
	tree.BaseIntervalDays, tree.MinIntervalDays, tree.MaxIntervalDays = 7, 1, 60
	for _, sp := range []*domain.Species{&herb, &tree} {
		if *sp, err = speciesRepo.CreateShared(ctx, *sp); err != nil {
			t.Fatal(err)
		}
	}
	plant := func(hh domain.HouseholdID, name string, species domain.Species, where domain.Location, watered time.Time) uuid.UUID {
		t.Helper()
		p := domain.Plant{
			Name: name, SpeciesID: species.ID, Location: where, PotDiameterCM: 20, FExposure: 1, Active: true, AcquiredAt: &watered,
		}
		if where == domain.Outdoor {
			p.FRain = 0.9
		}
		got, err := store.NewPlantRepo(pool).Create(ctx, hh, p)
		if err != nil {
			t.Fatal(err)
		}
		slug := domain.WaterSlug
		if _, err := store.NewCareEventRepo(pool).Add(ctx, hh, domain.CareEvent{
			PlantID: got.ID, Kind: domain.Water, TaskSlug: &slug, DoneAt: watered, Source: "web",
		}); err != nil {
			t.Fatal(err)
		}
		return got.ID
	}

	// A herb is due exactly 3 days after watering. Both of these are watered at an
	// hour that UTC puts on another day.
	//   Auckland, 1 March 08:00 is 28 February in UTC: due 4 March, not 3.
	//   Los Angeles, 28 February 20:00 is 1 March in UTC: due 3 March, not 4.
	basil := plant(a, "Basil", herb, domain.Indoor, time.Date(2026, time.March, 1, 8, 0, 0, 0, auckland))
	fern := plant(b, "Fern", herb, domain.Indoor, time.Date(2026, time.February, 28, 20, 0, 0, 0, losAngeles))

	// A tree in a 20 cm pot of peat holds 28.8 mm and is due at half of it. At 2 mm
	// a day that is day 8, 5 March for both. In Auckland 20 mm of rain at 90% is
	// forecast for the 6th: 0.9 * 20 * 0.9 = 16.2 mm covers 70% of the 16 mm
	// deficit, so the 5th is deferred, and on the 6th the rain has emptied it.
	treeA := plant(a, "Fig", tree, domain.Outdoor, time.Date(2026, time.February, 25, 12, 0, 0, 0, auckland))
	treeB := plant(b, "Fig", tree, domain.Outdoor, time.Date(2026, time.February, 25, 12, 0, 0, 0, losAngeles))

	meteo := openMeteoStub(t, clk, map[string]*time.Location{"-10": auckland, "30": losAngeles}, "-10", "2026-03-06")
	cfg := config.Config{BaseURL: "https://plants.example.invalid", WeatherEnabled: true, DiscordEnabled: true}
	loop, _ := newRuntime(pool, cfg, nil, clk, &weather.Client{BaseURL: meteo.URL}, log)
	for ; clk.now.Before(end); clk.now = clk.now.Add(30 * time.Minute) {
		loop.Tick(ctx)
	}

	const digest = "Plant care digest"
	want := map[domain.HouseholdID][]message{
		// 07:00 in Auckland is 18:00 UTC the day before.
		a: {
			{At: "2026-03-03 18:00", Title: digest, DueToday: []uuid.UUID{basil}},
			{At: "2026-03-04 18:00", Title: "Watering deferred for rain", Names: "Rain expected on 2026-03-05 — watering deferred for: Fig."},
			{At: "2026-03-04 18:00", Title: digest, Overdue: []uuid.UUID{basil}},
			{At: "2026-03-05 18:00", Title: digest, Overdue: []uuid.UUID{basil}},
		},
		// 20:00 in Los Angeles is 04:00 UTC the day after.
		b: {
			{At: "2026-03-04 04:00", Title: digest, DueToday: []uuid.UUID{fern}},
			{At: "2026-03-05 04:00", Title: digest, Overdue: []uuid.UUID{fern}},
			{At: "2026-03-06 04:00", Title: digest, Overdue: []uuid.UUID{fern}, DueToday: []uuid.UUID{treeB}},
		},
	}
	names := strings.NewReplacer(basil.String(), "A's Basil", treeA.String(), "A's Fig", fern.String(), "B's Fern", treeB.String(), "B's Fig")
	for hh, d := range map[domain.HouseholdID]*discordStub{a: discordA, b: discordB} {
		if !reflect.DeepEqual(d.got, want[hh]) {
			t.Errorf("household %s received\n%s\nwant\n%s", hh,
				names.Replace(fmt.Sprintf("%+v", d.got)), names.Replace(fmt.Sprintf("%+v", want[hh])))
		}
	}

	for hh, want := range map[domain.HouseholdID][]string{
		a: {"digest:2026-03-03 skipped", "digest:2026-03-04 sent", "digest:2026-03-05 sent", "digest:2026-03-06 sent"},
		b: {"digest:2026-03-02 skipped", "digest:2026-03-03 sent", "digest:2026-03-04 sent", "digest:2026-03-05 sent"},
	} {
		got := strs(t, pool, `SELECT dedupe_key || ' ' || status FROM notifications
			WHERE household_id = $1 AND kind = 'digest' ORDER BY dedupe_key`, uuid.UUID(hh))
		if !slices.Equal(got, want) {
			t.Errorf("digests of household %s = %v, want %v", hh, got, want)
		}
	}
}

// strs reads one text column, from every household's rows.
func strs(t *testing.T, pool *pgxpool.Pool, query string, args ...any) []string {
	t.Helper()
	var out []string
	everyone := pgx.TxOptions{BeginQuery: `BEGIN; SET LOCAL plantation.all_households = 'on'`}
	if err := pgx.BeginTxFunc(context.Background(), pool, everyone, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), query, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// testWriter fails the test on anything logged at error level.
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Errorf("logged: %s", p)
	return len(p), nil
}
