package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// home is the default household: every test that is not about isolation acts as it.
var home = domain.DefaultHouseholdID

func testDSN(t *testing.T) string {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("PLANTATION_TEST_DSN"))
	if dsn == "" {
		t.Skip("PLANTATION_TEST_DSN unset")
	}
	if err := checkTestDatabase(dsn); err != nil {
		t.Fatal(err)
	}
	return dsn
}

func checkTestDatabase(dsn string) error {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return fmt.Errorf("PLANTATION_TEST_DSN is not a usable DSN: %w", err)
	}
	if name := cfg.ConnConfig.Database; !strings.HasSuffix(name, "_test") {
		return fmt.Errorf("PLANTATION_TEST_DSN names database %q: these tests truncate every table, so the name must end in _test", name)
	}
	return nil
}

func TestCheckTestDatabaseAcceptsOnlyNamesEndingInTest(t *testing.T) {
	cases := []struct {
		name string
		dsn  string
		ok   bool
	}{
		{"url", "postgres://u:p@localhost:5432/plantation_test", true},
		{"url with parameters", "postgres://u:p@localhost:5432/plantation_test?sslmode=disable", true},
		{"keyword form", "host=localhost user=u dbname=plantation_test", true},
		{"the README's dev database", "postgres://plantation:plantation@localhost:5432/plantation", false},
		{"test in the middle of the name", "postgres://u:p@localhost:5432/plantation_test_copy", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkTestDatabase(c.dsn)
			if c.ok && err != nil {
				t.Fatalf("refused a test database: %v", err)
			}
			if !c.ok && err == nil {
				t.Fatal("accepted a database whose name does not end in _test")
			}
		})
	}
}

// owner is an ordinary role that owns every test database. The DSN's role is
// usually a superuser, which row-level security does not bind (SPEC §17).
const owner = "plantation_store_test"

var shared struct {
	sync.Once
	name string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if shared.name != "" {
		if admin, err := pgxpool.New(context.Background(), os.Getenv("PLANTATION_TEST_DSN")); err == nil {
			_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+shared.name+" WITH (FORCE)")
			admin.Close()
		}
	}
	os.Exit(code)
}

// connect opens database as role, or as the DSN's own role when that is empty.
func connect(t *testing.T, database, role string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testDSN(t))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if database != "" {
		cfg.ConnConfig.Database = database
	}
	if role != "" {
		cfg.ConnConfig.RuntimeParams["role"] = role
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func createDatabase(t *testing.T) string {
	t.Helper()
	admin := connect(t, "", "")
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `DO $$ BEGIN CREATE ROLE `+owner+`;
		EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL; END $$`); err != nil {
		t.Fatalf("creating the owner role: %v", err)
	}
	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	name := "plantation_store_" + hex.EncodeToString(raw[:]) + "_test"
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" OWNER "+owner); err != nil {
		t.Fatalf("CREATE DATABASE: %v", err)
	}
	return name
}

// migratedPool is an empty, current database, as the app would connect to it.
func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	testDSN(t)
	shared.Do(func() { shared.name = createDatabase(t) })
	pool := connect(t, shared.name, owner)
	if err := Migrate(context.Background(), pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	resetData(t, raw(t, pool))
	return pool
}

// raw is the same database seen whole, for seeding and checking rows that the
// repositories do not return.
func raw(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	return connect(t, pool.Config().ConnConfig.Database, "")
}

func resetData(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE notifications, room_climate_samples, weather_daily, tado_token,
			care_events, care_tasks, species_tasks, species_drafts, plants, species, rooms, household_tokens,
			household_settings, notification_targets, sessions, sign_in_links, invitations, memberships, users
		RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("resetData: %v", err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM households WHERE id <> $1`, uuid.UUID(home)); err != nil {
		t.Fatalf("resetData: %v", err)
	}
	if _, err := NewHouseholdRepo(pool).ImportSettings(ctx, home, settingsIn(t, "UTC"), ""); err != nil {
		t.Fatalf("resetData: %v", err)
	}
}

func settingsIn(t *testing.T, zone string) domain.HouseholdSettings {
	t.Helper()
	loc, err := time.LoadLocation(zone)
	if err != nil {
		t.Fatal(err)
	}
	return domain.HouseholdSettings{Zone: loc, DigestHour: 9}
}

// openFreshDB is a database with nothing in it, for tests of migrations.
func openFreshDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	name := createDatabase(t)
	admin := connect(t, "", "")
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Errorf("dropping %s: %v", name, err)
		}
	})
	return connect(t, name, owner)
}

func testSpecies(slug string) domain.Species {
	return domain.Species{
		Slug:             slug,
		CommonName:       "Test " + slug,
		ScientificName:   slug,
		Kc:               0.7,
		Substrate:        domain.Peat,
		MAD:              0.5,
		BaseIntervalDays: 7,
		MinIntervalDays:  3,
		MaxIntervalDays:  21,
		DormancyFactor:   1,
		MinTempC:         8,
	}
}

// mustSpecies adds a species to the shared catalog.
func mustSpecies(t *testing.T, repo *SpeciesRepo, slug string) domain.Species {
	t.Helper()
	out, err := repo.CreateShared(context.Background(), testSpecies(slug))
	if err != nil {
		t.Fatalf("CreateShared: %v", err)
	}
	return out
}

func mustRoom(t *testing.T, pool *pgxpool.Pool, hh domain.HouseholdID, name string) uuid.UUID {
	t.Helper()
	r, err := NewRoomRepo(pool).Create(context.Background(), hh, domain.Room{Name: name, Source: domain.RoomPosted})
	if err != nil {
		t.Fatalf("creating room %s: %v", name, err)
	}
	return r.ID
}
