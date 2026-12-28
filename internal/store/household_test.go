package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func mustHousehold(t *testing.T, repo *HouseholdRepo, name string) domain.HouseholdID {
	t.Helper()
	h, err := repo.Create(context.Background(), name, settingsIn(t, "UTC"))
	if err != nil {
		t.Fatalf("Create household %s: %v", name, err)
	}
	return h.ID
}

// householdRows dumps every row hh owns, so a call made on another household's
// behalf can be checked to have changed none of them.
func householdRows(t *testing.T, pool *pgxpool.Pool, hh domain.HouseholdID) string {
	t.Helper()
	queries := []string{
		`SELECT jsonb_agg(to_jsonb(p) ORDER BY p.id) FROM plants p WHERE p.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM care_events e
			JOIN plants p ON p.id = e.plant_id WHERE p.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM care_tasks t
			JOIN plants p ON p.id = t.plant_id WHERE p.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(s) ORDER BY s.room_id, s.observed_at)
			FROM room_climate_samples s WHERE s.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(n) ORDER BY n.id) FROM notifications n WHERE n.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(k)) FROM tado_token k WHERE k.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(s)) FROM household_settings s WHERE s.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(n)) FROM notification_targets n WHERE n.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(s) ORDER BY s.id) FROM species s WHERE s.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(t) ORDER BY t.species_id, t.slug) FROM species_tasks t
			JOIN species s ON s.id = t.species_id WHERE s.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(m) ORDER BY m.user_id) FROM memberships m WHERE m.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(i) ORDER BY i.id) FROM invitations i WHERE i.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(r) ORDER BY r.id) FROM rooms r WHERE r.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(k) ORDER BY k.id) FROM household_tokens k WHERE k.household_id = $1`,
		`SELECT jsonb_agg(to_jsonb(d) ORDER BY d.id) FROM species_drafts d WHERE d.household_id = $1`,
	}
	var dump string
	for _, q := range queries {
		var rows *string
		if err := pool.QueryRow(context.Background(), q, uuid.UUID(hh)).Scan(&rows); err != nil {
			t.Fatalf("dumping household rows: %v", err)
		}
		if rows != nil {
			dump += *rows
		}
		dump += "\n"
	}
	return dump
}

func TestHouseholdRepoCreateGetListOldestFirst(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewHouseholdRepo(pool)

	first := mustHousehold(t, repo, "First")
	second := mustHousehold(t, repo, "Second")

	got, err := repo.Get(ctx, first)
	if err != nil || got.Name != "First" || got.CreatedAt.IsZero() {
		t.Fatalf("Get = %+v, %v", got, err)
	}
	list, err := repo.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var ids []domain.HouseholdID
	for _, h := range list {
		ids = append(ids, h.ID)
	}
	want := []domain.HouseholdID{domain.DefaultHouseholdID, first, second}
	if len(ids) != len(want) || ids[0] != want[0] || ids[1] != want[1] || ids[2] != want[2] {
		t.Fatalf("List order = %v, want %v (oldest first)", ids, want)
	}
	if _, err := repo.Get(ctx, domain.HouseholdID(uuid.New())); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get of a missing household = %v, want ErrNotFound", err)
	}
}

// Two households holding the same plant name, Tado room id and dedupe key: every
// scoped method, called for A, sees only A's rows, and called for A with B's
// ids, finds nothing and leaves every one of B's rows as it was.
func TestHouseholdIsolation(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	households := NewHouseholdRepo(pool)
	plants := NewPlantRepo(pool)
	events := NewCareEventRepo(pool)
	tasks := NewCareTaskRepo(pool)
	climate := NewClimateRepo(pool)
	notes := NewNotificationRepo(pool)
	tado := NewTadoTokenRepo(pool)
	targets := NewNotificationTargetRepo(pool)
	species := NewSpeciesRepo(pool)
	members := NewMemberRepo(pool)
	users := NewUserRepo(pool)
	rooms := NewRoomRepo(pool)
	tokens := NewHouseholdTokenRepo(pool)
	all := raw(t, pool)
	catalog := mustSpecies(t, species, "monstera-deliciosa")

	a := mustHousehold(t, households, "A")
	b := mustHousehold(t, households, "B")
	neverLinked := mustHousehold(t, households, "C")

	const (
		tadoRoom  = "1"
		digestKey = "digest:2026-09-11"
		bOnlyKey  = "ops:weather_stale:2026-09-11"
		bOnlyKey2 = "rain_skip:2026-09-12"
		tempA     = 21.0
		tempB     = 18.0
		monstera  = "Monstera"
	)
	sampledAt := time.Date(2026, time.September, 11, 12, 0, 0, 0, time.UTC)
	day := domain.Date{Year: 2026, Month: time.September, Day: 11}
	wateredAt := time.Date(2026, time.September, 1, 9, 0, 0, 0, time.UTC)
	snoozeUntil := domain.Date{Year: 2026, Month: time.October, Day: 1}

	type seeded struct {
		plant   domain.Plant
		water   domain.CareEvent
		species domain.Species
		member  domain.User
		invited uuid.UUID
		room    domain.Room
		token   HouseholdToken
	}
	invitedUntil := invitedAt.Add(fortnight)
	seed := func(hh domain.HouseholdID, homeID string, temp float64) seeded {
		t.Helper()
		room, err := rooms.Create(ctx, hh, domain.Room{Name: "Hall", Source: domain.RoomTado, TadoRoomID: tadoRoom})
		if err != nil {
			t.Fatalf("seeding room: %v (a name and a Tado id are per household)", err)
		}
		token, err := tokens.Create(ctx, hh, "pi", []byte(homeID))
		if err != nil {
			t.Fatalf("seeding household token: %v", err)
		}
		p, err := plants.Create(ctx, hh, domain.Plant{
			Name: monstera, SpeciesID: catalog.ID, Location: domain.Indoor,
			RoomID: &room.ID, PotDiameterCM: 18, FExposure: 1, Active: true,
		})
		if err != nil {
			t.Fatalf("seeding plant: %v", err)
		}
		ev, err := events.Add(ctx, hh, domain.CareEvent{
			PlantID: p.ID, Kind: domain.Water, DoneAt: wateredAt, Source: "web",
		})
		if err != nil {
			t.Fatalf("seeding care event: %v", err)
		}
		if err := tasks.Snooze(ctx, hh, p.ID, "prune", &snoozeUntil); err != nil {
			t.Fatalf("seeding care task: %v", err)
		}
		if err := tado.WithLock(ctx, hh, func(ctx context.Context, current TadoToken, w TadoTokenWriter) error {
			current.State = TadoLinked
			current.HomeID = &homeID
			return w.Write(ctx, current)
		}); err != nil {
			t.Fatalf("seeding tado token: %v", err)
		}
		if _, err := climate.AddSamples(ctx, hh, []ClimateSample{
			{RoomID: room.ID, ObservedAt: sampledAt, TempC: temp, HumidityPct: 50},
		}); err != nil {
			t.Fatalf("seeding climate sample: %v", err)
		}
		claimed, err := notes.Claim(ctx, hh, digestKey, "digest")
		if err != nil || !claimed {
			t.Fatalf("seeding notification: claimed=%v err=%v (a dedupe key is per household)", claimed, err)
		}
		private, err := species.Create(ctx, hh, testSpecies("ficus-lyrata"))
		if err != nil {
			t.Fatalf("seeding private species: %v", err)
		}
		member, err := users.EnsureMember(ctx, homeID+"@example.com", hh)
		if err != nil {
			t.Fatalf("seeding member: %v", err)
		}
		if err := members.Invite(ctx, hh, member.ID, "guest@example.com", invitedAt, invitedUntil); err != nil {
			t.Fatalf("seeding invitation: %v", err)
		}
		open, err := members.Invitations(ctx, hh, invitedAt)
		if err != nil || len(open) != 1 {
			t.Fatalf("seeding invitation: %+v, %v", open, err)
		}
		return seeded{plant: p, water: ev, species: private, member: member, invited: open[0].ID, room: room, token: token}
	}
	sa := seed(a, "home-a", tempA)
	sb := seed(b, "home-b", tempB)
	for _, key := range []string{bOnlyKey, bOnlyKey2} {
		if _, err := notes.Claim(ctx, b, key, "ops"); err != nil {
			t.Fatal(err)
		}
	}

	for hh, url := range map[domain.HouseholdID]string{a: "https://hooks.example/a", b: "https://hooks.example/b"} {
		if err := targets.SetWebhook(ctx, hh, url); err != nil {
			t.Fatal(err)
		}
	}

	bBefore := householdRows(t, all, b)
	covered := map[string]bool{}
	check := func(method string, f func(t *testing.T)) {
		covered[method] = true
		t.Run(method, func(t *testing.T) {
			f(t)
			if after := householdRows(t, all, b); after != bBefore {
				t.Errorf("B's rows changed\nbefore: %s\nafter:  %s", bBefore, after)
			}
		})
	}
	notFound := func(t *testing.T, call string, err error) {
		t.Helper()
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("%s with B's id = %v, want ErrNotFound", call, err)
		}
	}
	notificationStatus := func(t *testing.T, hh domain.HouseholdID, key string) string {
		t.Helper()
		var status string
		if err := all.QueryRow(ctx, `SELECT status FROM notifications WHERE household_id = $1 AND dedupe_key = $2`,
			uuid.UUID(hh), key).Scan(&status); err != nil {
			t.Fatalf("reading notification %s: %v", key, err)
		}
		return status
	}

	check("PlantRepo.Get", func(t *testing.T) {
		got, err := plants.Get(ctx, a, sa.plant.ID)
		if err != nil || got.ID != sa.plant.ID {
			t.Errorf("Get(A, A's plant) = %+v, %v", got, err)
		}
		_, err = plants.Get(ctx, a, sb.plant.ID)
		notFound(t, "Get", err)
	})
	check("PlantRepo.List", func(t *testing.T) {
		list, err := plants.List(ctx, a)
		if err != nil || len(list) != 1 || list[0].Plant.ID != sa.plant.ID {
			t.Errorf("List(A) = %+v, %v; want only A's %q", list, err, monstera)
		}
	})
	var created domain.Plant
	check("PlantRepo.Create", func(t *testing.T) {
		var err error
		created, err = plants.Create(ctx, a, domain.Plant{
			Name: monstera, SpeciesID: catalog.ID, Location: domain.Outdoor,
			InGround: true, FExposure: 1, Active: true,
		})
		if err != nil {
			t.Fatalf("Create(A): %v", err)
		}
		if _, err := plants.Get(ctx, a, created.ID); err != nil {
			t.Errorf("created plant not in A: %v", err)
		}
		if _, err := plants.Get(ctx, b, created.ID); !errors.Is(err, ErrNotFound) {
			t.Errorf("created plant visible to B: %v", err)
		}
		hijack := sb.plant
		hijack.Name = "written by A"
		if _, err := plants.Create(ctx, a, hijack); err == nil {
			t.Error("Create(A) reusing B's plant id succeeded")
		}
		_, err = plants.Create(ctx, a, domain.Plant{
			Name: "Of B's species", SpeciesID: sb.species.ID, Location: domain.Indoor,
			PotDiameterCM: 12, FExposure: 1, Active: true,
		})
		notFound(t, "Create with a species", err)
		_, err = plants.Create(ctx, a, domain.Plant{
			Name: "In B's room", SpeciesID: catalog.ID, Location: domain.Indoor, RoomID: &sb.room.ID,
			PotDiameterCM: 12, FExposure: 1, Active: true,
		})
		notFound(t, "Create in a room", err)
	})
	check("PlantRepo.Update", func(t *testing.T) {
		mine := sa.plant
		mine.Notes = "A's notes"
		if err := plants.Update(ctx, a, mine); err != nil {
			t.Errorf("Update(A, A's plant): %v", err)
		}
		if got, _ := plants.Get(ctx, a, mine.ID); got.Notes != "A's notes" {
			t.Errorf("A's update not applied: %q", got.Notes)
		}
		theirs := sb.plant
		theirs.Notes = "written by A"
		notFound(t, "Update", plants.Update(ctx, a, theirs))
		mine.SpeciesID = sb.species.ID
		notFound(t, "Update to a species", plants.Update(ctx, a, mine))
		mine.SpeciesID = sa.species.ID
		if err := plants.Update(ctx, a, mine); err != nil {
			t.Errorf("Update(A) to A's own species: %v", err)
		}
		mine.RoomID = &sb.room.ID
		notFound(t, "Update to a room", plants.Update(ctx, a, mine))
	})
	check("PlantRepo.Delete", func(t *testing.T) {
		notFound(t, "Delete", plants.Delete(ctx, a, sb.plant.ID))
		if err := plants.Delete(ctx, a, created.ID); err != nil {
			t.Errorf("Delete(A, A's plant): %v", err)
		}
		if got, _ := plants.Get(ctx, a, created.ID); got.Active {
			t.Error("A's delete left the plant active")
		}
	})

	check("CareEventRepo.Add", func(t *testing.T) {
		ev, err := events.Add(ctx, a, domain.CareEvent{
			PlantID: sa.plant.ID, Kind: domain.Inspect, DoneAt: wateredAt, Source: "web",
		})
		if err != nil || ev.PlantID != sa.plant.ID {
			t.Errorf("Add(A, A's plant) = %+v, %v", ev, err)
		}
		_, err = events.Add(ctx, a, domain.CareEvent{
			PlantID: sb.plant.ID, Kind: domain.Inspect, DoneAt: wateredAt, Source: "web",
		})
		notFound(t, "Add", err)
	})
	check("CareEventRepo.LatestByKind", func(t *testing.T) {
		got, err := events.LatestByKind(ctx, a, sa.plant.ID)
		if err != nil || !hasEvent(got, sa.water.ID) {
			t.Errorf("LatestByKind(A, A's plant) = %+v, %v; want A's watering", got, err)
		}
		got, err = events.LatestByKind(ctx, a, sb.plant.ID)
		if err != nil || len(got) != 0 {
			t.Errorf("LatestByKind(A, B's plant) = %+v, %v; want empty", got, err)
		}
	})
	check("CareEventRepo.LatestByKindForPlants", func(t *testing.T) {
		got, err := events.LatestByKindForPlants(ctx, a, []uuid.UUID{sa.plant.ID, sb.plant.ID})
		if err != nil {
			t.Fatalf("LatestByKindForPlants: %v", err)
		}
		if !hasEvent(got[sa.plant.ID], sa.water.ID) {
			t.Errorf("A's plant missing A's watering: %+v", got)
		}
		if _, ok := got[sb.plant.ID]; ok || len(got) != 1 {
			t.Errorf("batch read for A returned B's plant: %+v", got)
		}
	})
	check("CareEventRepo.Void", func(t *testing.T) {
		notFound(t, "Void", events.Void(ctx, a, sb.water.ID))
		if err := events.Void(ctx, a, sa.water.ID); err != nil {
			t.Errorf("Void(A, A's event): %v", err)
		}
	})

	uid := uuid.New()
	check("CareEventRepo.AddOnce", func(t *testing.T) {
		prune := domain.CareEvent{UID: uid, PlantID: sa.plant.ID, Kind: domain.Prune, DoneAt: wateredAt, Source: "api"}
		if ev, created, err := events.AddOnce(ctx, a, prune); err != nil || !created || ev.UID != uid {
			t.Errorf("AddOnce(A, A's plant) = %+v, %v, %v", ev, created, err)
		}
		theirs := prune
		theirs.PlantID, theirs.UID = sb.plant.ID, sb.water.UID
		theirs.Kind = domain.Water
		_, _, err := events.AddOnce(ctx, a, theirs)
		notFound(t, "AddOnce repeating B's event", err)
		theirs.UID = uuid.New()
		_, _, err = events.AddOnce(ctx, a, theirs)
		notFound(t, "AddOnce", err)
	})
	check("CareEventRepo.History", func(t *testing.T) {
		got, err := events.History(ctx, a, sa.plant.ID)
		if err != nil || len(got) != 2 || hasEvent(got, sa.water.ID) {
			t.Errorf("History(A, A's plant) = %+v, %v; want A's inspection and pruning, not the voided watering", got, err)
		}
		got, err = events.History(ctx, a, sb.plant.ID)
		if err != nil || len(got) != 0 {
			t.Errorf("History(A, B's plant) = %+v, %v; want empty", got, err)
		}
	})
	check("CareEventRepo.VoidUID", func(t *testing.T) {
		notFound(t, "VoidUID", events.VoidUID(ctx, a, sb.plant.ID, sb.water.UID))
		notFound(t, "VoidUID through A's plant", events.VoidUID(ctx, a, sa.plant.ID, sb.water.UID))
		if err := events.VoidUID(ctx, a, sa.plant.ID, uid); err != nil {
			t.Errorf("VoidUID(A, A's event): %v", err)
		}
	})

	check("CareTaskRepo.List", func(t *testing.T) {
		got, err := tasks.List(ctx, a, sa.plant.ID)
		if err != nil || len(got) != 1 || got[0].PlantID != sa.plant.ID {
			t.Errorf("List(A, A's plant) = %+v, %v; want A's prune control", got, err)
		}
		got, err = tasks.List(ctx, a, sb.plant.ID)
		if err != nil || len(got) != 0 {
			t.Errorf("List(A, B's plant) = %+v, %v; want empty", got, err)
		}
	})
	check("CareTaskRepo.ListForPlants", func(t *testing.T) {
		got, err := tasks.ListForPlants(ctx, a, []uuid.UUID{sa.plant.ID, sb.plant.ID})
		if err != nil {
			t.Fatalf("ListForPlants: %v", err)
		}
		if len(got[sa.plant.ID]) != 1 {
			t.Errorf("A's plant controls = %+v", got[sa.plant.ID])
		}
		if _, ok := got[sb.plant.ID]; ok || len(got) != 1 {
			t.Errorf("batch read for A returned B's plant: %+v", got)
		}
	})
	check("CareTaskRepo.Upsert", func(t *testing.T) {
		got, err := tasks.Upsert(ctx, a, CareTask{PlantID: sa.plant.ID, TaskSlug: "repot"})
		if err != nil || got.PlantID != sa.plant.ID || got.Enabled {
			t.Errorf("Upsert(A, A's plant) = %+v, %v", got, err)
		}
		_, err = tasks.Upsert(ctx, a, CareTask{PlantID: sb.plant.ID, TaskSlug: "prune"})
		notFound(t, "Upsert", err)
	})
	check("CareTaskRepo.Enable", func(t *testing.T) {
		if err := tasks.Enable(ctx, a, sa.plant.ID, domain.WaterSlug); err != nil {
			t.Errorf("Enable(A, A's plant): %v", err)
		}
		notFound(t, "Enable", tasks.Enable(ctx, a, sb.plant.ID, domain.WaterSlug))
	})
	check("CareTaskRepo.Disable", func(t *testing.T) {
		if err := tasks.Disable(ctx, a, sa.plant.ID, "prune"); err != nil {
			t.Errorf("Disable(A, A's plant): %v", err)
		}
		notFound(t, "Disable", tasks.Disable(ctx, a, sb.plant.ID, "prune"))
	})
	check("CareTaskRepo.Snooze", func(t *testing.T) {
		later := snoozeUntil.AddDays(30)
		if err := tasks.Snooze(ctx, a, sa.plant.ID, "prune", &later); err != nil {
			t.Errorf("Snooze(A, A's plant): %v", err)
		}
		notFound(t, "Snooze", tasks.Snooze(ctx, a, sb.plant.ID, "prune", &later))
	})

	check("ClimateRepo.LatestSample", func(t *testing.T) {
		got, err := climate.LatestSample(ctx, a, sa.room.ID)
		if err != nil || got.TempC != tempA {
			t.Errorf("LatestSample(A, A's room) = %+v, %v; want %.1f °C", got, err, tempA)
		}
		_, err = climate.LatestSample(ctx, a, sb.room.ID)
		notFound(t, "LatestSample", err)
	})
	check("ClimateRepo.LatestSamples", func(t *testing.T) {
		got, err := climate.LatestSamples(ctx, a)
		if err != nil || len(got) != 1 || got[sa.room.ID].TempC != tempA {
			t.Errorf("LatestSamples(A) = %+v, %v; want A's %.1f °C alone", got, err, tempA)
		}
	})
	check("ClimateRepo.DailyMeans", func(t *testing.T) {
		got, err := climate.DailyMeans(ctx, a, sa.room.ID, time.UTC, day, day)
		if err != nil || len(got) != 1 || got[0].TempC != tempA {
			t.Errorf("DailyMeans(A, A's room) = %+v, %v; want %.1f °C alone", got, err, tempA)
		}
		got, err = climate.DailyMeans(ctx, a, sb.room.ID, time.UTC, day, day)
		if err != nil || len(got) != 0 {
			t.Errorf("DailyMeans(A, B's room) = %+v, %v; want empty", got, err)
		}
	})
	check("ClimateRepo.AddSamples", func(t *testing.T) {
		later := sampledAt.Add(time.Hour)
		added, err := climate.AddSamples(ctx, a, []ClimateSample{
			{RoomID: sa.room.ID, ObservedAt: sampledAt, TempC: 30, HumidityPct: 40},
			{RoomID: sa.room.ID, ObservedAt: later, TempC: 25, HumidityPct: 45},
			{RoomID: sb.room.ID, ObservedAt: later, TempC: 25, HumidityPct: 45},
		})
		if err != nil || added != 1 {
			t.Errorf("AddSamples(A) = %d, %v; want only the new sample of A's own room", added, err)
		}
		if got, _ := climate.DailyMeans(ctx, a, sa.room.ID, time.UTC, day, day); len(got) != 1 || got[0].TempC != (tempA+25)/2 {
			t.Errorf("A's existing sample overwritten: %+v", got)
		}
	})

	check("RoomRepo.List", func(t *testing.T) {
		got, err := rooms.List(ctx, a)
		if err != nil || len(got) != 1 || got[0] != sa.room {
			t.Errorf("List(A) = %+v, %v; want A's %+v", got, err, sa.room)
		}
	})
	check("RoomRepo.TadoInUse", func(t *testing.T) {
		got, err := rooms.TadoInUse(ctx, a)
		if err != nil || len(got) != 1 || got[0] != sa.room {
			t.Errorf("TadoInUse(A) = %+v, %v; want A's %+v", got, err, sa.room)
		}
	})
	check("RoomRepo.Get", func(t *testing.T) {
		if got, err := rooms.Get(ctx, a, sa.room.ID); err != nil || got != sa.room {
			t.Errorf("Get(A, A's room) = %+v, %v", got, err)
		}
		_, err := rooms.Get(ctx, a, sb.room.ID)
		notFound(t, "Get", err)
	})
	var attic domain.Room
	check("RoomRepo.Create", func(t *testing.T) {
		var err error
		attic, err = rooms.Create(ctx, a, domain.Room{Name: "Attic", Source: domain.RoomPosted})
		if err != nil {
			t.Fatalf("Create(A): %v", err)
		}
		_, err = rooms.Get(ctx, b, attic.ID)
		notFound(t, "Get by B", err)
	})
	check("RoomRepo.Update", func(t *testing.T) {
		attic.Name = "Loft"
		if got, err := rooms.Update(ctx, a, domain.Room{ID: attic.ID, Name: "Loft"}); err != nil || got != attic {
			t.Errorf("Update(A, A's room) = %+v, %v; want %+v", got, err, attic)
		}
		_, err := rooms.Update(ctx, a, domain.Room{ID: sb.room.ID, Name: "written by A"})
		notFound(t, "Update", err)
	})
	check("RoomRepo.Delete", func(t *testing.T) {
		notFound(t, "Delete", rooms.Delete(ctx, a, sb.room.ID))
		if err := rooms.Delete(ctx, a, attic.ID); err != nil {
			t.Errorf("Delete(A, A's room): %v", err)
		}
	})

	drafts := NewDraftRepo(pool)
	begun := NewDraft{Now: invitedAt, Model: "m", Most: 1, Budget: 100, Counted: true, Limit: 1, Since: invitedAt.AddDate(0, 0, -1)}
	var draftA, draftB uuid.UUID
	for hh, id := range map[domain.HouseholdID]*uuid.UUID{a: &draftA, b: &draftB} {
		var err error
		if *id, err = drafts.Start(ctx, hh, begun); err != nil {
			t.Fatalf("Start, though only the other household may have started one: %v", err)
		}
	}
	bBefore = householdRows(t, all, b)
	check("DraftRepo.Count", func(t *testing.T) {
		if n, err := drafts.Count(ctx, a, begun.Since, invitedAt); err != nil || n != 1 {
			t.Errorf("Count(A) = %d, %v; want A's one", n, err)
		}
	})
	check("DraftRepo.Finish", func(t *testing.T) {
		if err := drafts.Finish(ctx, a, draftA, DraftEnd{}); err != nil {
			t.Errorf("Finish(A, A's draft): %v", err)
		}
		notFound(t, "Finish", drafts.Finish(ctx, a, draftB, DraftEnd{}))
	})

	check("HouseholdTokenRepo.List", func(t *testing.T) {
		got, err := tokens.List(ctx, a)
		if err != nil || len(got) != 1 || got[0] != sa.token {
			t.Errorf("List(A) = %+v, %v; want A's %+v", got, err, sa.token)
		}
	})
	check("HouseholdTokenRepo.Create", func(t *testing.T) {
		if _, err := tokens.Create(ctx, a, "second", []byte("a's second")); err != nil {
			t.Fatalf("Create(A): %v", err)
		}
		if hh, err := tokens.Household(ctx, []byte("a's second"), invitedAt); err != nil || hh != a {
			t.Errorf("the token A made is %v's, %v", hh, err)
		}
	})
	check("HouseholdTokenRepo.Delete", func(t *testing.T) {
		notFound(t, "Delete", tokens.Delete(ctx, a, sb.token.ID))
		if err := tokens.Delete(ctx, a, sa.token.ID); err != nil {
			t.Errorf("Delete(A, A's token): %v", err)
		}
		_, err := tokens.Household(ctx, []byte("home-a"), invitedAt)
		notFound(t, "Household of a deleted token", err)
	})

	check("NotificationRepo.MarkSent", func(t *testing.T) {
		if err := notes.MarkSent(ctx, a, digestKey); err != nil {
			t.Errorf("MarkSent(A): %v", err)
		}
		if s := notificationStatus(t, a, digestKey); s != NotificationSent {
			t.Errorf("A's %s status = %q, want sent", digestKey, s)
		}
		notFound(t, "MarkSent", notes.MarkSent(ctx, a, bOnlyKey))
	})
	check("NotificationRepo.MarkFailed", func(t *testing.T) {
		if err := notes.MarkFailed(ctx, a, digestKey, "boom"); err != nil {
			t.Errorf("MarkFailed(A): %v", err)
		}
		if s := notificationStatus(t, a, digestKey); s != NotificationFailed {
			t.Errorf("A's %s status = %q, want failed", digestKey, s)
		}
		notFound(t, "MarkFailed", notes.MarkFailed(ctx, a, bOnlyKey, "boom"))
	})
	check("NotificationRepo.Claim", func(t *testing.T) {
		if again, err := notes.Claim(ctx, a, digestKey, "digest"); err != nil || again {
			t.Errorf("Claim(A, A's key) = %v, %v; want false", again, err)
		}
		if claimed, err := notes.Claim(ctx, a, bOnlyKey2, "ops"); err != nil || !claimed {
			t.Errorf("Claim(A, a key only B holds) = %v, %v; want true", claimed, err)
		}
	})
	check("NotificationRepo.RecordSkipped", func(t *testing.T) {
		if err := notes.RecordSkipped(ctx, a, bOnlyKey, "ops"); err != nil {
			t.Fatalf("RecordSkipped(A, a key only B holds): %v", err)
		}
		if s := notificationStatus(t, a, bOnlyKey); s != NotificationSkipped {
			t.Errorf("A's %s status = %q, want skipped", bOnlyKey, s)
		}
	})

	check("TadoTokenRepo.Load", func(t *testing.T) {
		got, err := tado.Load(ctx, a)
		if err != nil || got.State != TadoLinked || got.HomeID == nil || *got.HomeID != "home-a" {
			t.Errorf("Load(A) = %+v, %v; want A's link", got, err)
		}
		got, err = tado.Load(ctx, neverLinked)
		if err != nil || got.State != TadoUnlinked || got.HomeID != nil {
			t.Errorf("Load(never linked) = %+v, %v; want unlinked and no error", got, err)
		}
	})
	check("TadoTokenRepo.WithLock", func(t *testing.T) {
		moved := "home-a2"
		if err := tado.WithLock(ctx, a, func(ctx context.Context, current TadoToken, w TadoTokenWriter) error {
			if current.HomeID == nil || *current.HomeID != "home-a" {
				t.Errorf("WithLock(A) handed %+v, want A's link", current)
			}
			current.HomeID = &moved
			return w.Write(ctx, current)
		}); err != nil {
			t.Fatalf("WithLock(A): %v", err)
		}
		if got, _ := tado.Load(ctx, a); got.HomeID == nil || *got.HomeID != moved {
			t.Errorf("A's write not applied: %+v", got)
		}
		if err := tado.WithLock(ctx, neverLinked, func(ctx context.Context, current TadoToken, w TadoTokenWriter) error {
			if current.State != TadoUnlinked {
				t.Errorf("missing row handed as %+v, want unlinked", current)
			}
			current.State = TadoNeedsReauth
			return w.Write(ctx, current)
		}); err != nil {
			t.Fatalf("WithLock(never linked): %v", err)
		}
		if got, _ := tado.Load(ctx, neverLinked); got.State != TadoNeedsReauth {
			t.Errorf("row created by WithLock = %+v", got)
		}
	})

	check("HouseholdRepo.HasSettings", func(t *testing.T) {
		if ok, err := households.HasSettings(ctx, a); err != nil || !ok {
			t.Errorf("HasSettings(A) = %v, %v", ok, err)
		}
	})
	check("HouseholdRepo.UpdateSettings", func(t *testing.T) {
		if err := households.UpdateSettings(ctx, a, settingsIn(t, "Asia/Kathmandu")); err != nil {
			t.Fatalf("UpdateSettings(A): %v", err)
		}
		if got, _ := households.Get(ctx, a); got.Settings.Zone.String() != "Asia/Kathmandu" {
			t.Errorf("A's zone = %v after its update", got.Settings.Zone)
		}
	})
	check("HouseholdRepo.ImportSettings", func(t *testing.T) {
		if imported, err := households.ImportSettings(ctx, a, settingsIn(t, "UTC"), "https://hooks.example/new"); err != nil || imported {
			t.Errorf("ImportSettings over A's settings = %v, %v; want false", imported, err)
		}
	})
	check("NotificationTargetRepo.Webhook", func(t *testing.T) {
		if got, err := targets.Webhook(ctx, a); err != nil || got != "https://hooks.example/a" {
			t.Errorf("Webhook(A) = %q, %v", got, err)
		}
		if got, err := targets.Webhook(ctx, neverLinked); err != nil || got != "" {
			t.Errorf("Webhook(no target) = %q, %v; want empty and no error", got, err)
		}
	})
	check("NotificationTargetRepo.SetWebhook", func(t *testing.T) {
		if err := targets.SetWebhook(ctx, a, "https://hooks.example/a2"); err != nil {
			t.Fatal(err)
		}
		if got, _ := targets.Webhook(ctx, a); got != "https://hooks.example/a2" {
			t.Errorf("Webhook(A) after replacing = %q", got)
		}
	})
	check("NotificationTargetRepo.ClearWebhook", func(t *testing.T) {
		for range 2 {
			if err := targets.ClearWebhook(ctx, a); err != nil {
				t.Errorf("ClearWebhook(A): %v", err)
			}
		}
	})
	check("NotificationTargetRepo.HasWebhook", func(t *testing.T) {
		if ok, err := targets.HasWebhook(ctx, a); err != nil || ok {
			t.Errorf("HasWebhook(A) after clearing = %v, %v", ok, err)
		}
		if ok, err := targets.HasWebhook(ctx, b); err != nil || !ok {
			t.Errorf("HasWebhook(B) = %v, %v; want its own still there", ok, err)
		}
	})

	check("SpeciesRepo.Get", func(t *testing.T) {
		for _, id := range []uuid.UUID{catalog.ID, sa.species.ID} {
			if got, err := species.Get(ctx, a, id); err != nil || got.ID != id {
				t.Errorf("Get(A, %s) = %+v, %v", id, got, err)
			}
		}
		_, err := species.Get(ctx, a, sb.species.ID)
		notFound(t, "Get", err)
	})
	check("SpeciesRepo.FindBySlug", func(t *testing.T) {
		if got, err := species.FindBySlug(ctx, a, "ficus-lyrata"); err != nil || got.ID != sa.species.ID {
			t.Errorf("FindBySlug(A, a slug both hold) = %+v, %v; want A's", got, err)
		}
		_, err := species.FindBySlug(ctx, neverLinked, "ficus-lyrata")
		notFound(t, "FindBySlug", err)
	})
	check("SpeciesRepo.List", func(t *testing.T) {
		list, err := species.List(ctx, a)
		if err != nil || len(list) != 2 || list[0].ID != sa.species.ID || list[1].ID != catalog.ID {
			t.Errorf("List(A) = %+v, %v; want A's own and the shared one", list, err)
		}
	})
	check("SpeciesRepo.Create", func(t *testing.T) {
		got, err := species.Create(ctx, a, testSpecies("hoya-carnosa"))
		if err != nil || got.HouseholdID == nil || *got.HouseholdID != a {
			t.Fatalf("Create(A) = %+v, %v; want a species of A's", got, err)
		}
		_, err = species.Get(ctx, b, got.ID)
		notFound(t, "Get by B", err)
	})
	check("SpeciesRepo.Update", func(t *testing.T) {
		mine := sa.species
		mine.CommonName = "A's fig"
		if err := species.Update(ctx, a, mine); err != nil {
			t.Errorf("Update(A, A's species): %v", err)
		}
		if got, _ := species.Get(ctx, a, mine.ID); got.CommonName != "A's fig" {
			t.Errorf("A's update not applied: %q", got.CommonName)
		}
		notFound(t, "Update", species.Update(ctx, a, sb.species))
		shared := catalog
		shared.CommonName = "written by A"
		if err := species.Update(ctx, a, shared); !errors.Is(err, ErrNotFound) {
			t.Errorf("Update(A, a shared species) = %v, want ErrNotFound", err)
		}
		if got, _ := species.Get(ctx, a, catalog.ID); got.CommonName != catalog.CommonName {
			t.Errorf("A changed the shared catalog: %q", got.CommonName)
		}
	})

	check("MemberRepo.List", func(t *testing.T) {
		got, err := members.List(ctx, a)
		if err != nil || len(got) != 1 || got[0].User != sa.member || got[0].JoinedAt.IsZero() {
			t.Errorf("List(A) = %+v, %v; want A's member", got, err)
		}
	})
	check("MemberRepo.Invitations", func(t *testing.T) {
		got, err := members.Invitations(ctx, a, invitedAt)
		if err != nil || len(got) != 1 || got[0].ID != sa.invited || got[0].HouseholdName != "A" ||
			got[0].InvitedBy != sa.member.Email || !got[0].ExpiresAt.Equal(invitedUntil) {
			t.Errorf("Invitations(A) = %+v, %v; want A's", got, err)
		}
	})
	check("MemberRepo.Invite", func(t *testing.T) {
		if err := members.Invite(ctx, a, sa.member.ID, "other@example.com", invitedAt, invitedUntil); err != nil {
			t.Errorf("Invite(A): %v", err)
		}
		if got, _ := members.Invitations(ctx, a, invitedAt); len(got) != 2 {
			t.Errorf("A's invitations = %+v, want two", got)
		}
	})
	check("MemberRepo.Revoke", func(t *testing.T) {
		notFound(t, "Revoke", members.Revoke(ctx, a, sb.invited))
		if err := members.Revoke(ctx, a, sa.invited); err != nil {
			t.Errorf("Revoke(A, A's invitation): %v", err)
		}
	})
	check("MemberRepo.Remove", func(t *testing.T) {
		notFound(t, "Remove", members.Remove(ctx, a, sb.member.ID))
		if _, err := users.EnsureMember(ctx, "second@example.com", a); err != nil {
			t.Fatal(err)
		}
		if err := members.Remove(ctx, a, sa.member.ID); err != nil {
			t.Errorf("Remove(A, A's member): %v", err)
		}
	})

	for _, m := range scopedRepoMethods(t) {
		if !covered[m] {
			t.Errorf("scoped method %s has no isolation assertion", m)
		}
	}
}

func hasEvent(events []domain.CareEvent, id int64) bool {
	for _, e := range events {
		if e.ID == id {
			return true
		}
	}
	return false
}

func TestStaleClaimsNameEachRowsHousehold(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	notes := NewNotificationRepo(pool)
	other := mustHousehold(t, NewHouseholdRepo(pool), "Other")

	for _, hh := range []domain.HouseholdID{home, other} {
		if claimed, err := notes.Claim(ctx, hh, "digest:2026-09-12", "digest"); err != nil || !claimed {
			t.Fatalf("Claim(%s) = %v, %v", hh, claimed, err)
		}
	}
	stale, err := notes.StaleClaims(ctx, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatalf("StaleClaims: %v", err)
	}
	owners := map[domain.HouseholdID]bool{}
	for _, n := range stale {
		owners[n.HouseholdID] = true
	}
	if len(stale) != 2 || !owners[home] || !owners[other] {
		t.Fatalf("StaleClaims = %+v, want one claim from each household, each naming its owner", stale)
	}
}
