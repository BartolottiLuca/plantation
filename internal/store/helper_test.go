package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

func testLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func openPool(t *testing.T, dsn string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	pool, err := Open(ctx, dsn, testLog())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := openPool(t, testDSN(t))
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	resetData(t, pool)
	return pool
}

func resetData(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	_, err := pool.Exec(ctx, `
		TRUNCATE notifications, room_climate_samples, weather_daily, tado_token,
			care_events, care_tasks, species_tasks, plants, species
		RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("resetData: %v", err)
	}
	if _, err := pool.Exec(ctx, `TRUNCATE household_settings, notification_targets`); err != nil {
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

func openFreshDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := testDSN(t)
	ctx := context.Background()

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	adminCfg := cfg.Copy()
	adminCfg.ConnConfig.Database = "postgres"
	admin, err := pgxpool.NewWithConfig(ctx, adminCfg)
	if err != nil {
		t.Fatalf("admin pool: %v", err)
	}

	var raw [6]byte
	if _, err := rand.Read(raw[:]); err != nil {
		admin.Close()
		t.Fatalf("rand: %v", err)
	}
	name := "pl_c02_" + hex.EncodeToString(raw[:])
	ident := pgx.Identifier{name}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+ident); err != nil {
		admin.Close()
		t.Fatalf("CREATE DATABASE: %v", err)
	}

	testCfg := cfg.Copy()
	testCfg.ConnConfig.Database = name
	testCfg.HealthCheckPeriod = poolHealthCheckPeriod
	testCfg.MaxConnLifetime = poolMaxConnLifetime
	testCfg.ConnConfig.ConnectTimeout = poolConnectTimeout
	pool, err := pgxpool.NewWithConfig(ctx, testCfg)
	if err != nil {
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+ident)
		admin.Close()
		t.Fatalf("test pool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+ident)
		admin.Close()
		t.Fatalf("test ping: %v", err)
	}

	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(),
			`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			name)
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+ident)
		admin.Close()
	})
	return pool
}

func mustSpecies(t *testing.T, repo *SpeciesRepo, slug string) {
	t.Helper()
	s := domain.Species{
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
	if err := repo.Create(context.Background(), s); err != nil {
		t.Fatalf("Create species: %v", err)
	}
}
