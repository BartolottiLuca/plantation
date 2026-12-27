package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

func TestImportSettingsHappensOnce(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo, targets := NewHouseholdRepo(pool), NewNotificationTargetRepo(pool)
	if _, err := raw(t, pool).Exec(ctx, `DELETE FROM household_settings`); err != nil {
		t.Fatal(err)
	}

	first := settingsIn(t, "America/Los_Angeles")
	first.DigestHour = 7
	first.Coordinates = &domain.Coordinates{Lat: 10, Lon: 20}
	if imported, err := repo.ImportSettings(ctx, home, first, "https://hooks.example/first"); err != nil || !imported {
		t.Fatalf("first import = %v, %v", imported, err)
	}
	if got, _ := targets.Webhook(ctx, home); got != "https://hooks.example/first" {
		t.Fatalf("webhook after import = %q", got)
	}
	if err := targets.ClearWebhook(ctx, home); err != nil {
		t.Fatal(err)
	}

	if imported, err := repo.ImportSettings(ctx, home, settingsIn(t, "UTC"), "https://hooks.example/second"); err != nil || imported {
		t.Fatalf("second import = %v, %v; want false", imported, err)
	}
	got, err := repo.Get(ctx, home)
	if err != nil {
		t.Fatal(err)
	}
	s := got.Settings
	if s.Zone.String() != "America/Los_Angeles" || s.DigestHour != 7 || s.Coordinates == nil || *s.Coordinates != *first.Coordinates || s.UpdatedAt.IsZero() {
		t.Errorf("settings after a second import = %+v, want the first", s)
	}
	if url, _ := targets.Webhook(ctx, home); url != "" {
		t.Errorf("a removed webhook came back: %q", url)
	}
}

func TestSettingsRefuseATimezoneEitherSideDoesNotKnow(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewHouseholdRepo(pool)
	for _, zone := range []*time.Location{nil, time.Local, time.FixedZone("Mars/Phobos", 0)} {
		s := domain.HouseholdSettings{Zone: zone, DigestHour: 9}
		if _, err := repo.Create(ctx, "Refused", s); !errors.Is(err, ErrInvalidTimezone) {
			t.Errorf("Create in %v = %v, want ErrInvalidTimezone", zone, err)
		}
		if err := repo.UpdateSettings(ctx, home, s); !errors.Is(err, ErrInvalidTimezone) {
			t.Errorf("UpdateSettings to %v = %v, want ErrInvalidTimezone", zone, err)
		}
	}
	// Go's half of the check is skipped here: Postgres must refuse on its own.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT now() AT TIME ZONE $1`, "Mars/Phobos"); err == nil {
		t.Error("Postgres accepted Mars/Phobos")
	}
	list, err := repo.List(ctx)
	if err != nil || len(list) != 1 {
		t.Errorf("a refused Create left a household behind: %+v, %v", list, err)
	}
}

func TestStoredCoordinatesKeepTheirWeatherKey(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewHouseholdRepo(pool)
	for _, c := range []domain.Coordinates{
		{Lat: 51.50735, Lon: -0.12776}, {Lat: -36.8485, Lon: 174.7635}, {Lat: 1.0005, Lon: 2.0015},
		{Lat: 34.0525, Lon: -0.0004}, {Lat: 0, Lon: 0}, {Lat: 89.9995, Lon: -179.9995}, {Lat: 8.1235, Lon: 0.0625},
	} {
		s := settingsIn(t, "UTC")
		s.Coordinates = &c
		if err := repo.UpdateSettings(ctx, home, s); err != nil {
			t.Fatal(err)
		}
		got, err := repo.Get(ctx, home)
		if err != nil {
			t.Fatal(err)
		}
		if got.Settings.Coordinates.Key() != c.Key() {
			t.Errorf("%v stored as key %s, want %s", c, got.Settings.Coordinates.Key(), c.Key())
		}
	}
}

func TestListReturnsTheHouseholdsItCanRead(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewHouseholdRepo(pool)
	broken := mustHousehold(t, repo, "Broken")
	fine := mustHousehold(t, repo, "Fine")
	if _, err := raw(t, pool).Exec(ctx, `UPDATE household_settings SET timezone = 'Nowhere/Land' WHERE household_id = $1`,
		uuid.UUID(broken)); err != nil {
		t.Fatal(err)
	}
	list, err := repo.List(ctx)
	if err == nil || !strings.Contains(err.Error(), broken.String()) {
		t.Errorf("error = %v, want one naming %s", err, broken)
	}
	if len(list) != 2 || list[0].ID != home || list[1].ID != fine {
		t.Errorf("list = %+v, want the two readable households", list)
	}
}

func TestDailyMeansGroupByTheHouseholdsCivilDay(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewClimateRepo(pool)
	for _, name := range []string{"America/Los_Angeles", "Pacific/Auckland", "Asia/Kathmandu"} {
		zone, err := time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
		// 14 March 2027 is a 23-hour day in Los Angeles; 4 April a 25-hour one in Auckland.
		for _, day := range []domain.Date{{Year: 2027, Month: 3, Day: 14}, {Year: 2027, Month: 4, Day: 4}} {
			room := mustRoom(t, pool, home, name+day.String())
			at := func(d domain.Date, h, m int) time.Time {
				return time.Date(d.Year, d.Month, d.Day, h, m, 0, 0, zone)
			}
			if _, err := repo.AddSamples(ctx, home, []ClimateSample{
				{RoomID: room, ObservedAt: at(day.AddDays(-1), 23, 30), TempC: 10},
				{RoomID: room, ObservedAt: at(day, 0, 30), TempC: 20},
				{RoomID: room, ObservedAt: at(day, 23, 30), TempC: 22},
				{RoomID: room, ObservedAt: at(day.AddDays(1), 0, 0), TempC: 30},
			}); err != nil {
				t.Fatal(err)
			}
			got, err := repo.DailyMeans(ctx, home, room, zone, day, day)
			if err != nil || len(got) != 1 || got[0].Date != day || got[0].TempC != 21 {
				t.Errorf("%s %s = %+v, %v; want 21 °C from that day's two samples", name, day, got, err)
			}
		}
	}
}
