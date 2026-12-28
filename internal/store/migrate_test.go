package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/catalog"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestMigrateTwiceOnFreshDBLeavesIdenticalState(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	first := schemaDump(t, pool)

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	second := schemaDump(t, pool)

	if first != second {
		t.Fatalf("schema changed on second migrate\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
	if !strings.Contains(first, "0001_init.sql") {
		t.Fatalf("schema_migrations missing 0001_init.sql:\n%s", first)
	}
	if !strings.Contains(first, "0002_in_ground.sql") {
		t.Fatalf("schema_migrations missing 0002_in_ground.sql:\n%s", first)
	}
	if !strings.Contains(first, "tado_token\tunlinked") {
		t.Fatalf("seeded tado_token row missing:\n%s", first)
	}
	if n := strings.Count(first, "\nhousehold\t"); n != 1 || !strings.Contains(first, "\nhousehold\t"+home.String()+"\tHome\n") {
		t.Fatalf("want exactly the default household, found %d:\n%s", n, first)
	}
}

func TestMigrateAlreadyAppliedIsNoop(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()

	beforeCount, beforeApplied := migrationSnapshot(t, pool)
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate on already-migrated db: %v", err)
	}
	afterCount, afterApplied := migrationSnapshot(t, pool)
	if afterCount != beforeCount {
		t.Fatalf("schema_migrations count %d -> %d", beforeCount, afterCount)
	}
	if beforeApplied != afterApplied {
		t.Fatalf("applied_at changed on no-op migrate: %s -> %s", beforeApplied, afterApplied)
	}
}

func schemaDump(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder

	rows, err := pool.Query(ctx, `
		SELECT c.relname, a.attname,
			pg_catalog.format_type(a.atttypid, a.atttypmod), a.attnotnull
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_attribute a ON a.attrelid = c.oid
		WHERE n.nspname = 'public' AND a.attnum > 0 AND NOT a.attisdropped
			AND c.relkind IN ('r', 'S')
		ORDER BY 1, 2`)
	if err != nil {
		t.Fatalf("columns: %v", err)
	}
	for rows.Next() {
		var rel, att, typ string
		var notnull bool
		if err := rows.Scan(&rel, &att, &typ, &notnull); err != nil {
			rows.Close()
			t.Fatalf("scan columns: %v", err)
		}
		b.WriteString(rel + "\t" + att + "\t" + typ + "\t")
		if notnull {
			b.WriteString("notnull\n")
		} else {
			b.WriteString("null\n")
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("columns: %v", err)
	}

	idx, err := pool.Query(ctx, `
		SELECT indexname, indexdef FROM pg_indexes
		WHERE schemaname = 'public'
		ORDER BY 1, 2`)
	if err != nil {
		t.Fatalf("indexes: %v", err)
	}
	for idx.Next() {
		var name, def string
		if err := idx.Scan(&name, &def); err != nil {
			idx.Close()
			t.Fatalf("scan indexes: %v", err)
		}
		b.WriteString(name + "\t" + def + "\n")
	}
	idx.Close()

	cons, err := pool.Query(ctx, `
		SELECT conname, pg_get_constraintdef(oid)
		FROM pg_constraint
		WHERE connamespace = 'public'::regnamespace
		ORDER BY 1, 2`)
	if err != nil {
		t.Fatalf("constraints: %v", err)
	}
	for cons.Next() {
		var name, def string
		if err := cons.Scan(&name, &def); err != nil {
			cons.Close()
			t.Fatalf("scan constraints: %v", err)
		}
		b.WriteString(name + "\t" + def + "\n")
	}
	cons.Close()

	vers, err := pool.Query(ctx, `SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatalf("versions: %v", err)
	}
	for vers.Next() {
		var v string
		if err := vers.Scan(&v); err != nil {
			vers.Close()
			t.Fatalf("scan versions: %v", err)
		}
		b.WriteString("migration\t" + v + "\n")
	}
	vers.Close()

	households, err := pool.Query(ctx, `SELECT id::text, name FROM households ORDER BY id`)
	if err != nil {
		t.Fatalf("households: %v", err)
	}
	for households.Next() {
		var id, name string
		if err := households.Scan(&id, &name); err != nil {
			households.Close()
			t.Fatalf("scan households: %v", err)
		}
		b.WriteString("household\t" + id + "\t" + name + "\n")
	}
	households.Close()

	policies, err := pool.Query(ctx, `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity, p.policyname, p.cmd, p.qual
		FROM pg_policies p JOIN pg_class c ON c.oid = (quote_ident(p.schemaname) || '.' || quote_ident(p.tablename))::regclass
		ORDER BY 1, 4`)
	if err != nil {
		t.Fatalf("policies: %v", err)
	}
	for policies.Next() {
		var table, name, cmd, qual string
		var enabled, forced bool
		if err := policies.Scan(&table, &enabled, &forced, &name, &cmd, &qual); err != nil {
			policies.Close()
			t.Fatalf("scan policies: %v", err)
		}
		fmt.Fprintf(&b, "policy\t%s\t%v\t%v\t%s\t%s\t%s\n", table, enabled, forced, name, cmd, qual)
	}
	policies.Close()

	var state string
	if err := raw(t, pool).QueryRow(ctx, `SELECT state FROM tado_token WHERE household_id = $1`, uuid.UUID(home)).Scan(&state); err != nil {
		t.Fatalf("tado_token seed: %v", err)
	}
	b.WriteString("tado_token\t" + state + "\n")
	return b.String()
}

func migrationSnapshot(t *testing.T, pool *pgxpool.Pool) (int, string) {
	t.Helper()
	var count int
	var applied string
	err := pool.QueryRow(context.Background(), `
		SELECT count(*), coalesce(max(applied_at)::text, '')
		FROM schema_migrations`).Scan(&count, &applied)
	if err != nil {
		t.Fatalf("migrationSnapshot: %v", err)
	}
	return count, applied
}

// TestSpeciesTasksMigrationPreservesPreMigrationData seeds a database as it
// existed just before 0004_species_tasks.sql — species with the three old
// fixed-task columns, a care_task row keyed by kind, and a care_event logged
// by kind — then runs the real Migrate and checks nothing was lost or
// guessed. care_events is append-only and, per SPEC §5, the only
// irreplaceable table; this is the test that stands between this migration
// and a plant's history disappearing.
func TestSpeciesTasksMigrationPreservesPreMigrationData(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()

	applyMigrationsThrough(t, pool, "0003_pot_diameter_cm.sql")

	var basilID string
	err := pool.QueryRow(ctx, `
		INSERT INTO species (slug, common_name, placement, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c,
			prune_interval_days, prune_months, fert_interval_days, fert_months, repot_interval_days)
		VALUES ('ocimum-basilicum', 'Basil', 'outdoor', 1.1, 'peat', 0.5, 4, 1, 10, 10,
			14, '{5,6,7,8,9}', 14, '{4,5,6,7,8,9}', NULL)
		RETURNING slug`).Scan(&basilID)
	if err != nil {
		t.Fatalf("seeding species: %v", err)
	}

	var plantID string
	if err := pool.QueryRow(ctx, `
		INSERT INTO plants (name, species_slug, location, pot_diameter_cm)
		VALUES ('Windowsill Basil', 'ocimum-basilicum', 'outdoor', 20)
		RETURNING id`).Scan(&plantID); err != nil {
		t.Fatalf("seeding plant: %v", err)
	}

	if _, err := pool.Exec(ctx, `
		INSERT INTO care_tasks (plant_id, kind, enabled) VALUES ($1, 'prune', true)`,
		plantID); err != nil {
		t.Fatalf("seeding care_task: %v", err)
	}

	doneAt := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	var eventID int64
	if err := pool.QueryRow(ctx, `
		INSERT INTO care_events (plant_id, kind, done_at, source)
		VALUES ($1, 'prune', $2, 'web') RETURNING id`, plantID, doneAt).Scan(&eventID); err != nil {
		t.Fatalf("seeding care_event: %v", err)
	}

	applyMigrationsThrough(t, pool, "0004_species_tasks.sql")

	// The event: kind intact, task_slug NULL — not guessed, not dropped.
	var kind string
	var taskSlug *string
	if err := pool.QueryRow(ctx, `SELECT kind, task_slug FROM care_events WHERE id = $1`, eventID).
		Scan(&kind, &taskSlug); err != nil {
		t.Fatalf("reading migrated event: %v", err)
	}
	if kind != "prune" {
		t.Errorf("event kind = %q, want prune", kind)
	}
	if taskSlug != nil {
		t.Errorf("event task_slug = %v, want nil (legacy event)", taskSlug)
	}

	// The control row: re-keyed to the task slug the migration derived.
	var controlSlug string
	var enabled bool
	if err := pool.QueryRow(ctx, `
		SELECT task_slug, enabled FROM care_tasks WHERE plant_id = $1`, plantID).
		Scan(&controlSlug, &enabled); err != nil {
		t.Fatalf("reading migrated care_task: %v", err)
	}
	if controlSlug != "prune" || !enabled {
		t.Errorf("care_task = (%q, enabled=%v), want (prune, true)", controlSlug, enabled)
	}

	// species_tasks: both fixed tasks carried across, repot correctly absent.
	rows, err := pool.Query(ctx, `
		SELECT slug, kind, label, interval_days, active_months, sort_order
		FROM species_tasks WHERE species_slug = $1 ORDER BY sort_order`, basilID)
	if err != nil {
		t.Fatalf("reading species_tasks: %v", err)
	}
	defer rows.Close()
	type gotTask struct {
		slug, kind, label string
		days              int
		months            []int32
		sort              int
	}
	var got []gotTask
	for rows.Next() {
		var g gotTask
		if err := rows.Scan(&g.slug, &g.kind, &g.label, &g.days, &g.months, &g.sort); err != nil {
			t.Fatalf("scanning species_tasks: %v", err)
		}
		got = append(got, g)
	}
	if len(got) != 2 {
		t.Fatalf("species_tasks = %+v, want exactly prune and fertilize", got)
	}
	if got[0].slug != "prune" || got[0].kind != "prune" || got[0].days != 14 || got[0].sort != 0 {
		t.Errorf("prune task = %+v", got[0])
	}
	if got[1].slug != "fertilize" || got[1].kind != "fertilize" || got[1].days != 14 || got[1].sort != 1 {
		t.Errorf("fertilize task = %+v", got[1])
	}

	// species: old columns gone, description present.
	var description string
	if err := pool.QueryRow(ctx, `SELECT description FROM species WHERE slug = $1`, basilID).
		Scan(&description); err != nil {
		t.Fatalf("reading species.description: %v", err)
	}
	if description != "" {
		t.Errorf("description = %q, want empty default", description)
	}
	var oldColumnCount int
	if err := pool.QueryRow(ctx, `
		SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'species' AND column_name IN
			('prune_interval_days', 'prune_months', 'fert_interval_days', 'fert_months', 'repot_interval_days')`).
		Scan(&oldColumnCount); err != nil {
		t.Fatalf("checking dropped columns: %v", err)
	}
	if oldColumnCount != 0 {
		t.Errorf("%d old species task columns still present, want 0", oldColumnCount)
	}
}

// applyMigrationsThrough applies the pending embedded migrations up to and
// including lastFile, marking each applied in schema_migrations exactly as
// Migrate would — so a later real call to Migrate sees the same "already
// applied" state a database mid-rollout would have, and only runs what comes
// after.
func applyMigrationsThrough(t *testing.T, pool *pgxpool.Pool, lastFile string) {
	t.Helper()
	ctx := context.Background()
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquiring conn: %v", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET plantation.all_households = 'on'`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, `RESET plantation.all_households`) }()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version text PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)`); err != nil {
		t.Fatalf("creating schema_migrations: %v", err)
	}

	applied, err := appliedVersions(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	names, err := listMigrationFiles()
	if err != nil {
		t.Fatalf("listing migrations: %v", err)
	}
	for _, name := range names {
		if applied[name] {
			continue
		}
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		if err := applyMigration(ctx, conn, name, string(body)); err != nil {
			t.Fatalf("applying %s: %v", name, err)
		}
		if name == lastFile {
			return
		}
	}
	t.Fatalf("migration file %q not found", lastFile)
}

func TestFreshDatabaseStartsWithACuratedCatalogThatValidates(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	list, err := NewSpeciesRepo(pool).List(ctx, home)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) < 30 {
		t.Errorf("fresh database has %d species, want the curated thirty or so", len(list))
	}
	names := map[string]string{}
	for _, s := range list {
		for _, err := range catalog.Validate(s) {
			t.Errorf("%s: %v", s.Slug, err)
		}
		if s.Origin != domain.OriginSeed || s.HouseholdID != nil || s.Retired {
			t.Errorf("%s: origin %q, household %v, retired %v; want shared, seeded and offered", s.Slug, s.Origin, s.HouseholdID, s.Retired)
		}
		// A draft of the same plant must land on this slug, not beside it.
		if got := species.Slugify(s.ScientificName); got != s.Slug {
			t.Errorf("%s: %q makes the slug %s", s.Slug, s.ScientificName, got)
		}
		if s.Description == "" || s.CareAdvice == "" {
			t.Errorf("%s has no description or no advice", s.Slug)
		}
		if other, taken := names[strings.ToLower(s.CommonName)]; taken {
			t.Errorf("%s and %s are both called %s", other, s.Slug, s.CommonName)
		}
		names[strings.ToLower(s.CommonName)] = s.Slug
	}
}

// An edited or retired species is somebody's decision, its missing tasks
// included, and a private one is not the shared catalog's.
func TestSeedMigrationLeavesEverySpeciesItFindsAsItIs(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	applyMigrationsThrough(t, pool, "0014_care_event_uid.sql")
	all := raw(t, pool)
	if _, err := all.Exec(ctx, `
		INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c, retired)
		VALUES ('monstera-deliciosa', 'Our monstera', 'Monstera deliciosa', 0.9, 'coir', 0.4, 5, 2, 12, 14, true),
			('hoya-carnosa', 'Wax plant', 'Hoya carnosa', 0.4, 'peat', 0.7, 14, 5, 40, 10, false);
		INSERT INTO species_tasks (species_id, slug, kind, label, interval_days)
			SELECT id, 'feed-monthly', 'fertilize', 'Feed monthly', 30 FROM species WHERE slug = 'monstera-deliciosa';
		INSERT INTO species (household_id, slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c)
		SELECT id, 'aloe-vera', 'My aloe', 'Aloe vera', 0.3, 'cactus', 0.8, 12, 5, 40, 5 FROM households;
		INSERT INTO plants (household_id, name, species_id, location, pot_diameter_cm)
			SELECT h.id, 'Hall', s.id, 'indoor', 18 FROM households h, species s WHERE s.slug = 'monstera-deliciosa'`); err != nil {
		t.Fatal(err)
	}
	found := func() string {
		t.Helper()
		var rows string
		if err := all.QueryRow(ctx, `SELECT concat(
			(SELECT jsonb_agg(to_jsonb(s) ORDER BY s.id) FROM species s WHERE origin <> 'seed'),
			(SELECT jsonb_agg(to_jsonb(t) ORDER BY t.species_id, t.slug) FROM species_tasks t JOIN species s ON s.id = t.species_id WHERE s.origin <> 'seed'),
			(SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM plants p))`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := found()
	applyMigrationsThrough(t, pool, "0015_seed_catalog.sql")
	if after := found(); after != before {
		t.Errorf("0015 changed what was there\nbefore: %s\nafter:  %s", before, after)
	}
	var monsteras, aloes int
	if err := all.QueryRow(ctx, `SELECT count(*) FILTER (WHERE slug = 'monstera-deliciosa'),
		count(*) FILTER (WHERE slug = 'aloe-vera' AND origin = 'seed') FROM species`).Scan(&monsteras, &aloes); err != nil {
		t.Fatal(err)
	}
	if monsteras != 1 || aloes != 1 {
		t.Errorf("%d monsteras and %d curated aloes, want one of each", monsteras, aloes)
	}
}

// A production database has been booting the catalog from YAML, so by the time
// 0005 runs its species already exist and plants reference them. The migration
// must keep every one of them, their tasks, the plants and the care history —
// care_events is the one table that cannot be rebuilt — while dropping
// species.placement and leaving each plant's own location alone.
func TestSpeciesMigrationOverALiveCatalogKeepsEverything(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	applyMigrationsThrough(t, pool, "0004_species_tasks.sql")

	// Pre-0005 shape, as the YAML boot upsert wrote it.
	if _, err := pool.Exec(ctx, `
		INSERT INTO species (slug, common_name, scientific_name, placement, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, dormant_months, dormancy_factor,
			min_temp_c, frost_tender, description, care_advice)
		VALUES ('lavandula-angustifolia', 'English lavender', 'Lavandula angustifolia', 'outdoor', 0.4, 'cactus', 0.7,
			8, 4, 21, '{}', 1.0, -15, false, 'A Mediterranean sub-shrub.', 'Poor soil, full sun.');
		INSERT INTO species_tasks (species_slug, slug, kind, label, interval_days, active_months, sort_order)
		VALUES ('lavandula-angustifolia', 'spring-tidy', 'prune', 'Tidy after winter', 365, '{3}', 0),
			('lavandula-angustifolia', 'prune-after-flowering', 'prune', 'Cut back after flowering', 365, '{8}', 1)`); err != nil {
		t.Fatalf("inserting live-shaped catalog: %v", err)
	}
	var plantID string
	if err := pool.QueryRow(ctx, `INSERT INTO plants (name, species_slug, location, pot_diameter_cm)
		VALUES ('Windowsill lavender', 'lavandula-angustifolia', 'indoor', 18) RETURNING id`).Scan(&plantID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO care_events (plant_id, kind, task_slug, done_at, source)
		VALUES ($1, 'prune', 'spring-tidy', now(), 'web')`, plantID); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate over a live-shaped database: %v", err)
	}

	lav, err := NewSpeciesRepo(pool).FindBySlug(ctx, home, "lavandula-angustifolia")
	if err != nil {
		t.Fatalf("existing species lost: %v", err)
	}
	if lav.Kc != 0.4 || lav.CommonName != "English lavender" || lav.Description != "A Mediterranean sub-shrub." {
		t.Errorf("existing species changed: %+v", lav)
	}
	if lav.Origin != domain.OriginManual || lav.AIModel != "" || lav.AIDraftedAt != nil {
		t.Errorf("existing species provenance = %q/%q/%v, want manual", lav.Origin, lav.AIModel, lav.AIDraftedAt)
	}
	if len(lav.Tasks) != 2 || lav.Tasks[0].Slug != "spring-tidy" || lav.Tasks[0].OnlyIn != "" || lav.Tasks[1].OnlyIn != "" {
		t.Errorf("existing tasks = %+v, want both kept, in order, applying anywhere", lav.Tasks)
	}

	var cols, events int
	var loc string
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_name = 'species' AND column_name = 'placement'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 0 {
		t.Error("species.placement still exists")
	}
	if err := raw(t, pool).QueryRow(ctx, `SELECT location FROM plants WHERE id = $1`, plantID).Scan(&loc); err != nil {
		t.Fatalf("plant lost: %v", err)
	}
	if loc != "indoor" {
		t.Errorf("plant location = %q, want indoor", loc)
	}
	if err := raw(t, pool).QueryRow(ctx, `SELECT count(*) FROM care_events WHERE plant_id = $1`, plantID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Errorf("care_events = %d, want 1", events)
	}
}

func TestFreshDatabaseHoldsOnlyTheDefaultHousehold(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	repo := NewHouseholdRepo(pool)
	// SQL cannot see the seeds, so until cmd imports them the household is named as unusable.
	if list, err := repo.List(ctx); err == nil || len(list) != 0 {
		t.Fatalf("List before the import = %+v, %v; want nothing and an error", list, err)
	}
	if _, err := repo.ImportSettings(ctx, home, settingsIn(t, "UTC"), ""); err != nil {
		t.Fatalf("ImportSettings: %v", err)
	}
	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].ID != domain.DefaultHouseholdID || list[0].Name != "Home" {
		t.Fatalf("households = %+v, want exactly the default household, named Home", list)
	}
}

// The plant-owned tables carry their household through the plant (SPEC §17),
// so the tenancy migration has no business touching the irreplaceable history.
func TestHouseholdsMigrationNamesNoPlantOwnedTable(t *testing.T) {
	body, err := migrationFS.ReadFile("migrations/0006_households.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"care_events", "care_tasks"} {
		if strings.Contains(string(body), table) {
			t.Errorf("0006_households.sql names %s", table)
		}
	}
}

// A live database reaches 0006 holding plants, their history, the outbox,
// climate samples and a linked Tado token. Every row must come through
// unchanged and belong to the default household; a lost token chain costs a
// manual re-link.
func TestHouseholdsMigrationOverASeededDatabaseKeepsEverything(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	applyMigrationsThrough(t, pool, "0005_species_in_db.sql")

	if _, err := pool.Exec(ctx, `
		INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c)
		VALUES ('monstera-deliciosa', 'Monstera', 'Monstera deliciosa', 0.7, 'peat', 0.5, 9, 4, 21, 12);
		INSERT INTO species_tasks (species_slug, slug, kind, label, interval_days, sort_order)
		VALUES ('monstera-deliciosa', 'feed', 'fertilize', 'Feed', 28, 0);
		INSERT INTO plants (id, name, species_slug, location, place, tado_room_id, pot_diameter_cm, notes, acquired_at)
		VALUES ('11111111-1111-1111-1111-111111111111', 'Hallway Monstera', 'monstera-deliciosa',
				'indoor', 'hall', '1', 18, 'by the door', '2025-02-01 10:00Z'),
			('22222222-2222-2222-2222-222222222222', 'Bed Monstera', 'monstera-deliciosa',
				'outdoor', 'front bed', NULL, NULL, '', '2025-04-01 10:00Z');
		INSERT INTO care_events (plant_id, kind, task_slug, done_at, note, source, voided_at)
		VALUES ('11111111-1111-1111-1111-111111111111', 'water', 'water', '2026-09-01 09:00Z', 'soaked', 'web', NULL),
			('11111111-1111-1111-1111-111111111111', 'prune', NULL, '2025-03-01 09:00Z', '', 'cli', NULL),
			('22222222-2222-2222-2222-222222222222', 'water', 'water', '2026-09-02 09:00Z', '', 'web', '2026-09-02 10:00Z');
		INSERT INTO care_tasks (plant_id, task_slug, enabled, interval_days_override, snoozed_until)
		VALUES ('11111111-1111-1111-1111-111111111111', 'feed', false, 30, '2026-10-01'),
			('22222222-2222-2222-2222-222222222222', 'water', true, NULL, NULL);
		INSERT INTO notifications (dedupe_key, kind, status, claimed_at, sent_at, attempts, body, last_error)
		VALUES ('digest:2026-09-11', 'digest', 'sent', '2026-09-11 09:00Z', '2026-09-11 09:00:02Z', 1, 'embed', ''),
			('ops:tado_reauth:2026-09-12', 'ops', 'failed', '2026-09-12 09:00Z', NULL, 3, '', '404 from webhook');
		INSERT INTO room_climate_samples (tado_room_id, observed_at, temp_c, humidity_pct)
		VALUES ('1', '2026-09-11 12:00Z', 21.5, 48),
			('1', '2026-09-11 12:30Z', 22.0, 50),
			('2', '2026-09-11 12:00Z', 19.0, 55);
		UPDATE tado_token SET
			access_token = 'fixture-access', access_expires_at = '2026-09-11 12:10Z',
			refresh_token = 'fixture-refresh', previous_refresh_token = 'fixture-previous',
			refresh_obtained_at = '2026-09-10 12:00Z', home_id = '123456', state = 'linked',
			updated_at = '2026-09-11 12:00Z'
		WHERE id = 1`); err != nil {
		t.Fatalf("seeding a database at 0005: %v", err)
	}

	dump := func(q string) string {
		t.Helper()
		var out *string
		if err := pool.QueryRow(ctx, q).Scan(&out); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if out == nil {
			t.Fatalf("%s: no rows", q)
		}
		return *out
	}
	type table struct{ name, before, after string }
	tables := []table{
		{"plants",
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM plants r`,
			`SELECT jsonb_agg(to_jsonb(r) - 'household_id' ORDER BY r.id)::text FROM plants r`},
		{"care_events",
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM care_events r`,
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM care_events r`},
		{"care_tasks",
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM care_tasks r`,
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM care_tasks r`},
		{"notifications",
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id)::text FROM notifications r`,
			`SELECT jsonb_agg(to_jsonb(r) - 'household_id' ORDER BY r.id)::text FROM notifications r`},
		{"room_climate_samples",
			`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.tado_room_id, r.observed_at)::text FROM room_climate_samples r`,
			`SELECT jsonb_agg(to_jsonb(r) - 'household_id' ORDER BY r.tado_room_id, r.observed_at)::text FROM room_climate_samples r`},
		{"tado_token",
			`SELECT jsonb_agg(to_jsonb(r) - 'id')::text FROM tado_token r`,
			`SELECT jsonb_agg(to_jsonb(r) - 'household_id')::text FROM tado_token r`},
	}
	before := make([]string, len(tables))
	for i, tb := range tables {
		before[i] = dump(tb.before)
	}

	applyMigrationsThrough(t, pool, "0006_households.sql")

	for i, tb := range tables {
		if after := dump(tb.after); after != before[i] {
			t.Errorf("%s changed\nbefore: %s\nafter:  %s", tb.name, before[i], after)
		}
	}
	for _, name := range []string{"plants", "notifications", "room_climate_samples", "tado_token"} {
		var strays int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+name+` WHERE household_id IS DISTINCT FROM $1`,
			uuid.UUID(home)).Scan(&strays); err != nil {
			t.Fatal(err)
		}
		if strays != 0 {
			t.Errorf("%d %s rows outside the default household", strays, name)
		}
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate over a database seeded at 0005: %v", err)
	}
	if _, err := NewHouseholdRepo(pool).ImportSettings(ctx, home, settingsIn(t, "UTC"), ""); err != nil {
		t.Fatalf("ImportSettings: %v", err)
	}
	households, err := NewHouseholdRepo(pool).List(ctx)
	if err != nil || len(households) != 1 || households[0].ID != home {
		t.Errorf("households = %+v, %v; want only the default", households, err)
	}
	listed, err := NewPlantRepo(pool).List(ctx, home)
	if err != nil || len(listed) != 2 {
		t.Errorf("default household's plants = %d, %v; want 2", len(listed), err)
	}
	tok, err := NewTadoTokenRepo(pool).Load(ctx, home)
	if err != nil || tok.State != TadoLinked || tok.RefreshToken == nil || *tok.RefreshToken != "fixture-refresh" {
		t.Errorf("default household's Tado link = state %q, err %v; want linked with its refresh token", tok.State, err)
	}
	if again, err := NewNotificationRepo(pool).Claim(ctx, home, "digest:2026-09-11", "digest"); err != nil || again {
		t.Errorf("re-claiming a migrated key = %v, %v; want false", again, err)
	}
}

// Before 0007 nothing set acquired_at, so a plant with no logged care never
// came due. 0007 dates each such plant from the day it was added, and leaves
// every other column, and any acquired_at already set, alone.
func TestAcquiredAtBackfillDatesPlantsFromWhenTheyWereAdded(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	applyMigrationsThrough(t, pool, "0006_households.sql")

	if _, err := pool.Exec(ctx, `
		INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c)
		VALUES ('monstera-deliciosa', 'Monstera', 'Monstera deliciosa', 0.7, 'peat', 0.5, 9, 4, 21, 12)`); err != nil {
		t.Fatalf("seeding a species at 0006: %v", err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO plants (id, household_id, name, species_slug, location, pot_diameter_cm,
			acquired_at, created_at, updated_at)
		VALUES ('11111111-1111-1111-1111-111111111111', $1, 'Never logged', 'monstera-deliciosa',
				'indoor', 18, NULL, '2026-03-02 21:15Z', '2026-05-01 08:00Z'),
			('22222222-2222-2222-2222-222222222222', $1, 'Already dated', 'monstera-deliciosa',
				'indoor', 18, '2025-11-30 10:00Z', '2026-03-02 21:15Z', '2026-05-01 08:00Z')`,
		uuid.UUID(home)); err != nil {
		t.Fatalf("seeding plants at 0006: %v", err)
	}
	rest := `SELECT jsonb_agg(to_jsonb(r) - 'acquired_at' ORDER BY r.id)::text FROM plants r`
	var before string
	if err := pool.QueryRow(ctx, rest).Scan(&before); err != nil {
		t.Fatal(err)
	}

	applyMigrationsThrough(t, pool, "0007_acquired_at_backfill.sql")

	want := map[string]time.Time{
		"11111111-1111-1111-1111-111111111111": time.Date(2026, time.March, 2, 21, 15, 0, 0, time.UTC),
		"22222222-2222-2222-2222-222222222222": time.Date(2025, time.November, 30, 10, 0, 0, 0, time.UTC),
	}
	for id, at := range want {
		var got *time.Time
		if err := pool.QueryRow(ctx, `SELECT acquired_at FROM plants WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == nil || !got.Equal(at) {
			t.Errorf("plant %s acquired_at = %v, want %s", id, got, at)
		}
	}
	var after string
	if err := pool.QueryRow(ctx, rest).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Errorf("0007 changed more than acquired_at\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestSettingsMigrationChangesNoExistingRow(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	applyMigrationsThrough(t, pool, "0007_acquired_at_backfill.sql")
	if _, err := pool.Exec(ctx, `
		INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c)
		VALUES ('monstera-deliciosa', 'Monstera', 'Monstera deliciosa', 0.7, 'peat', 0.5, 9, 4, 21, 12);
		INSERT INTO species_tasks (species_slug, slug, kind, label, interval_days)
		VALUES ('monstera-deliciosa', 'feed', 'fertilize', 'Feed', 30);
		INSERT INTO plants (id, household_id, name, species_slug, location, pot_diameter_cm, acquired_at)
		SELECT '11111111-1111-1111-1111-111111111111', id, 'Fern', 'monstera-deliciosa', 'indoor', 18, now() FROM households;
		INSERT INTO care_events (plant_id, kind, done_at) VALUES ('11111111-1111-1111-1111-111111111111', 'water', now());
		INSERT INTO care_tasks (plant_id, task_slug) VALUES ('11111111-1111-1111-1111-111111111111', 'feed');
		INSERT INTO weather_daily (location_key, date, kind, et0_mm) VALUES ('1.000,2.000', '2026-09-01', 'observed', 3);
		INSERT INTO room_climate_samples (household_id, tado_room_id, observed_at, temp_c, humidity_pct)
		SELECT id, '1', now(), 20, 50 FROM households;
		INSERT INTO notifications (household_id, dedupe_key, kind, status) SELECT id, 'digest:2026-09-01', 'digest', 'sent' FROM households;
		UPDATE tado_token SET refresh_token = 'r', state = 'linked'`); err != nil {
		t.Fatalf("seeding at 0007: %v", err)
	}
	dump := func() string {
		var out string
		for _, table := range []string{"households", "species", "species_tasks", "plants", "care_events", "care_tasks",
			"weather_daily", "room_climate_samples", "notifications", "tado_token"} {
			var rows *string
			if err := pool.QueryRow(ctx, `SELECT jsonb_agg(to_jsonb(r))::text FROM `+table+` r`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if rows == nil {
				t.Fatalf("%s was not seeded", table)
			}
			out += table + *rows + "\n"
		}
		return out
	}
	before := dump()
	applyMigrationsThrough(t, pool, "0008_household_settings.sql")
	if after := dump(); after != before {
		t.Errorf("0008 changed existing rows\nbefore: %s\nafter:  %s", before, after)
	}
}

// seedAt0008 fills every table a live database holds before accounts exist.
func seedAt0008(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyMigrationsThrough(t, pool, "0008_household_settings.sql")
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad,
			base_interval_days, min_interval_days, max_interval_days, min_temp_c)
		VALUES ('monstera-deliciosa', 'Monstera', 'Monstera deliciosa', 0.7, 'peat', 0.5, 9, 4, 21, 12),
			('lavandula-angustifolia', 'Lavender', 'Lavandula angustifolia', 0.4, 'cactus', 0.7, 8, 4, 21, -15);
		INSERT INTO species_tasks (species_slug, slug, kind, label, interval_days, sort_order, only_in)
		VALUES ('monstera-deliciosa', 'feed', 'fertilize', 'Feed', 30, 0, NULL),
			('lavandula-angustifolia', 'prune-hard', 'prune', 'Hard prune', 365, 0, 'outdoor'),
			('lavandula-angustifolia', 'trim', 'prune', 'Trim', 365, 1, NULL);
		INSERT INTO plants (id, household_id, name, species_slug, location, pot_diameter_cm, acquired_at)
		SELECT v.id::uuid, h.id, v.name, v.slug, 'indoor', 18, now() FROM households h, (VALUES
			('11111111-1111-1111-1111-111111111111', 'Hall', 'monstera-deliciosa'),
			('22222222-2222-2222-2222-222222222222', 'Bed', 'lavandula-angustifolia'),
			('33333333-3333-3333-3333-333333333333', 'Study', 'monstera-deliciosa')) AS v (id, name, slug);
		INSERT INTO care_events (plant_id, kind, task_slug, done_at) VALUES
			('11111111-1111-1111-1111-111111111111', 'water', 'water', now()),
			('22222222-2222-2222-2222-222222222222', 'prune', 'trim', now());
		INSERT INTO care_tasks (plant_id, task_slug) VALUES ('22222222-2222-2222-2222-222222222222', 'trim');
		INSERT INTO weather_daily (location_key, date, kind, et0_mm) VALUES ('1.000,2.000', '2026-09-01', 'observed', 3);
		INSERT INTO room_climate_samples (household_id, tado_room_id, observed_at, temp_c, humidity_pct)
		SELECT id, '1', now(), 20, 50 FROM households;
		INSERT INTO notifications (household_id, dedupe_key, kind, status) SELECT id, 'digest:2026-09-01', 'digest', 'sent' FROM households;
		INSERT INTO household_settings (household_id, timezone, digest_hour) SELECT id, 'UTC', 9 FROM households;
		INSERT INTO notification_targets (household_id, discord_webhook_url) SELECT id, 'https://hooks.example/1' FROM households;
		UPDATE tado_token SET refresh_token = 'r', state = 'linked'`); err != nil {
		t.Fatalf("seeding at 0008: %v", err)
	}
}

// dumpRows is every row of each table, as JSON.
func dumpRows(t *testing.T, pool *pgxpool.Pool, tables ...string) string {
	t.Helper()
	var out strings.Builder
	for _, table := range tables {
		var rows *string
		if err := pool.QueryRow(context.Background(), `SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r))::text FROM `+table+` r`).Scan(&rows); err != nil {
			t.Fatalf("dumping %s: %v", table, err)
		}
		if rows == nil {
			t.Fatalf("%s was not seeded", table)
		}
		fmt.Fprintf(&out, "%s%s\n", table, *rows)
	}
	return out.String()
}

func TestAccountsMigrationChangesNoExistingRow(t *testing.T) {
	pool := openFreshDB(t)
	seedAt0008(t, pool)
	tables := []string{"households", "household_settings", "notification_targets", "species", "species_tasks", "plants",
		"care_events", "care_tasks", "weather_daily", "room_climate_samples", "notifications", "tado_token"}
	before := dumpRows(t, pool, tables...)
	applyMigrationsThrough(t, pool, "0009_accounts.sql")
	if after := dumpRows(t, pool, tables...); after != before {
		t.Errorf("0009 changed existing rows\nbefore: %s\nafter:  %s", before, after)
	}
	for _, table := range []string{"users", "memberships", "invitations", "sessions", "sign_in_links"} {
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s holds %d rows, %v; want none", table, n, err)
		}
	}
}

func TestSpeciesScopeMigrationKeepsEveryPlantOnItsSpecies(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	seedAt0008(t, pool)
	applyMigrationsThrough(t, pool, "0009_accounts.sql")

	untouched := []string{"care_events", "care_tasks", "households", "household_settings", "notification_targets",
		"weather_daily", "room_climate_samples", "notifications", "tado_token"}
	// Read through the slug before and the id after, the rest of each row must be the same.
	joined := func(tasks, plants string) string {
		t.Helper()
		var out strings.Builder
		for _, q := range []string{
			`SELECT jsonb_agg((to_jsonb(s) - 'id' - 'household_id') ORDER BY s.slug)::text FROM species s`,
			`SELECT jsonb_agg((to_jsonb(t) - 'species_id' - 'species_slug') || jsonb_build_object('of', s.slug) ORDER BY s.slug, t.slug)::text
				FROM species_tasks t JOIN species s ON ` + tasks,
			`SELECT jsonb_agg((to_jsonb(p) - 'species_id' - 'species_slug') || jsonb_build_object('of', s.slug) ORDER BY p.id)::text
				FROM plants p JOIN species s ON ` + plants,
		} {
			var rows string
			if err := pool.QueryRow(ctx, q).Scan(&rows); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			out.WriteString(rows + "\n")
		}
		return out.String()
	}
	beforeRest, before := dumpRows(t, pool, untouched...), joined("s.slug = t.species_slug", "s.slug = p.species_slug")
	applyMigrationsThrough(t, pool, "0010_species_scope.sql")
	if after := joined("s.id = t.species_id", "s.id = p.species_id"); after != before {
		t.Errorf("0010 lost or moved something\nbefore: %s\nafter:  %s", before, after)
	}
	if after := dumpRows(t, pool, untouched...); after != beforeRest {
		t.Errorf("0010 changed other tables\nbefore: %s\nafter:  %s", beforeRest, after)
	}
	var private int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM species WHERE household_id IS NOT NULL`).Scan(&private); err != nil || private != 0 {
		t.Errorf("%d species became private, %v; want all shared", private, err)
	}

	if err := Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	listed, err := NewPlantRepo(pool).List(ctx, home)
	if err != nil || len(listed) != 3 {
		t.Fatalf("List = %+v, %v; want the three plants", listed, err)
	}
	for _, p := range listed {
		if want := map[string]string{"Hall": "monstera-deliciosa", "Study": "monstera-deliciosa", "Bed": "lavandula-angustifolia"}[p.Plant.Name]; p.Species.Slug != want {
			t.Errorf("%s is now a %s, want %s", p.Plant.Name, p.Species.Slug, want)
		}
	}
}

// care_events is the table that cannot be rebuilt.
func TestMigrationsThatHaveNoBusinessWithCareTablesNameNone(t *testing.T) {
	for _, name := range []string{"0010_species_scope.sql", "0012_rooms.sql", "0013_household_tokens.sql",
		"0015_seed_catalog.sql", "0016_room_presets.sql", "0017_species_drafts.sql"} {
		body, err := migrationFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"care_events", "care_tasks"} {
			if strings.Contains(string(body), table) {
				t.Errorf("%s names %s", name, table)
			}
		}
	}
}

func TestRoomsMigrationKeepsEveryPlantInItsRoomAndEverySample(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	seedAt0008(t, pool)
	applyMigrationsThrough(t, pool, "0011_row_security.sql")
	all := raw(t, pool)
	if _, err := all.Exec(ctx, `
		INSERT INTO households (id, name) VALUES ('99999999-9999-9999-9999-999999999999', 'Other');
		UPDATE plants SET tado_room_id = '1' WHERE name = 'Hall';
		UPDATE plants SET tado_room_id = 'west 2' WHERE name = 'Study';
		UPDATE plants SET tado_room_id = '' WHERE name = 'Bed';
		INSERT INTO room_climate_samples (household_id, tado_room_id, observed_at, temp_c, humidity_pct) VALUES
			('99999999-9999-9999-9999-999999999999', '1', '2026-09-11 12:00Z', 18, 60),
			('99999999-9999-9999-9999-999999999999', 'no plant', '2026-09-11 12:00Z', 17, 61)`); err != nil {
		t.Fatal(err)
	}

	untouched := []string{"care_events", "care_tasks", "households", "household_settings", "notification_targets",
		"species", "species_tasks", "weather_daily", "notifications", "tado_token"}
	dump := func(q string) (out string) {
		t.Helper()
		if err := all.QueryRow(ctx, q).Scan(&out); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return out
	}
	rest := dumpRows(t, all, untouched...)
	plants := dump(`SELECT jsonb_agg((to_jsonb(p) - 'tado_room_id') || jsonb_build_object('room', NULLIF(p.tado_room_id, '')) ORDER BY p.id)::text FROM plants p`)
	samples := dump(`SELECT jsonb_agg((to_jsonb(s) - 'tado_room_id') || jsonb_build_object('room', s.tado_room_id)
		ORDER BY s.household_id, s.tado_room_id, s.observed_at)::text FROM room_climate_samples s`)

	applyMigrationsThrough(t, pool, "0012_rooms.sql")

	if after := dumpRows(t, all, untouched...); after != rest {
		t.Errorf("0012 changed other tables\nbefore: %s\nafter:  %s", rest, after)
	}
	if after := dump(`SELECT jsonb_agg((to_jsonb(p) - 'room_id') || jsonb_build_object('room', r.tado_room_id) ORDER BY p.id)::text
		FROM plants p LEFT JOIN rooms r ON r.id = p.room_id AND r.household_id = p.household_id`); after != plants {
		t.Errorf("0012 moved a plant\nbefore: %s\nafter:  %s", plants, after)
	}
	if after := dump(`SELECT jsonb_agg((to_jsonb(s) - 'room_id') || jsonb_build_object('room', r.tado_room_id)
		ORDER BY s.household_id, r.tado_room_id, s.observed_at)::text
		FROM room_climate_samples s JOIN rooms r ON r.id = s.room_id AND r.household_id = s.household_id`); after != samples {
		t.Errorf("0012 lost or moved a sample\nbefore: %s\nafter:  %s", samples, after)
	}
	if got := dump(`SELECT string_agg(name || '/' || source, ', ' ORDER BY household_id, name) FROM rooms`); got !=
		"Tado room 1/tado, Tado room west 2/tado, Tado room 1/tado, Tado room no plant/tado" {
		t.Errorf("rooms = %s", got)
	}
}

func TestCareEventUIDMigrationChangesNoExistingValue(t *testing.T) {
	pool := openFreshDB(t)
	ctx := context.Background()
	seedAt0008(t, pool)
	applyMigrationsThrough(t, pool, "0013_household_tokens.sql")
	all := raw(t, pool)
	if _, err := all.Exec(ctx, `INSERT INTO rooms (household_id, name, source) SELECT id, 'Shed', 'posted' FROM households`); err != nil {
		t.Fatal(err)
	}
	dump := func(row string) (out string) {
		t.Helper()
		if err := all.QueryRow(ctx, `SELECT jsonb_agg(`+row+` ORDER BY e.id)::text FROM care_events e`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before, others := dump(`to_jsonb(e)`), dumpRows(t, all, "plants", "care_tasks", "species", "rooms", "room_climate_samples")
	applyMigrationsThrough(t, pool, "0014_care_event_uid.sql")
	if after := dump(`to_jsonb(e) - 'uid'`); after != before {
		t.Errorf("0014 changed an event\nbefore: %s\nafter:  %s", before, after)
	}
	if after := dumpRows(t, all, "plants", "care_tasks", "species", "rooms", "room_climate_samples"); after != others {
		t.Errorf("0014 changed another table")
	}
	var rows, ids int
	if err := all.QueryRow(ctx, `SELECT count(*), count(DISTINCT uid) FROM care_events`).Scan(&rows, &ids); err != nil || rows != ids || rows != 2 {
		t.Errorf("%d events hold %d ids, %v; want one each", rows, ids, err)
	}
}
