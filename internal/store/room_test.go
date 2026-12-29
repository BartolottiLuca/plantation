package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

func TestRoomNamesAndTadoRoomsAreUniqueWithinAHousehold(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewRoomRepo(pool)
	hall, err := repo.Create(ctx, home, domain.Room{Name: "Hall", Source: domain.RoomTado, TadoRoomID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	attic, err := repo.Create(ctx, home, domain.Room{Name: "attic", Source: domain.RoomPosted})
	if err != nil {
		t.Fatal(err)
	}
	for name, r := range map[string]domain.Room{
		"name":      {Name: "Hall", Source: domain.RoomPosted},
		"tado room": {Name: "Other", Source: domain.RoomTado, TadoRoomID: "1"},
	} {
		if _, err := repo.Create(ctx, home, r); !errors.Is(err, ErrConflict) {
			t.Errorf("creating a second room with one %s = %v, want ErrConflict", name, err)
		}
	}
	if _, err := repo.Update(ctx, home, domain.Room{ID: attic.ID, Name: "Hall"}); !errors.Is(err, ErrConflict) {
		t.Errorf("renaming to a name that is taken = %v, want ErrConflict", err)
	}
	got, err := repo.List(ctx, home)
	if err != nil || !slices.Equal(got, []domain.Room{attic, hall}) {
		t.Errorf("List = %+v, %v; want attic then Hall", got, err)
	}
	// A second posted room must not collide on having no Tado id.
	if _, err := repo.Create(ctx, home, domain.Room{Name: "Shed", Source: domain.RoomPosted}); err != nil {
		t.Errorf("a second posted room: %v", err)
	}
}

func TestARoomHasAPresetExactlyWhenNothingMeasuresIt(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewRoomRepo(pool)
	bath, err := repo.Create(ctx, home, domain.Room{Name: "Bath", Source: domain.RoomPreset, Preset: &domain.Preset{TempC: 22, HumidityPct: 65}})
	if err != nil {
		t.Fatal(err)
	}
	bath.Name, bath.Preset = "Bathroom", &domain.Preset{TempC: 23.5, HumidityPct: 70}
	if _, err := repo.Update(ctx, home, bath); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, home, bath.ID)
	if err != nil || got.Name != "Bathroom" || got.Source != domain.RoomPreset || got.Preset == nil || *got.Preset != *bath.Preset {
		t.Errorf("Get = %+v with %+v, %v; want what was written", got, got.Preset, err)
	}

	for name, r := range map[string]domain.Room{
		"preset without one":     {Name: "X", Source: domain.RoomPreset},
		"posted with one":        {Name: "X", Source: domain.RoomPosted, Preset: &domain.Preset{TempC: 21, HumidityPct: 50}},
		"preset of a hot oven":   {Name: "X", Source: domain.RoomPreset, Preset: &domain.Preset{TempC: 180, HumidityPct: 50}},
		"preset of a dead probe": {Name: "X", Source: domain.RoomPreset, Preset: &domain.Preset{TempC: 21, HumidityPct: 0}},
	} {
		if _, err := repo.Create(ctx, home, r); err == nil {
			t.Errorf("a %s was stored", name)
		}
	}
}

func TestAHouseholdHasABoundedNumberOfRoomsAndTokens(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	other := mustHousehold(t, NewHouseholdRepo(pool), "Other")
	rooms, tokens := NewRoomRepo(pool), NewHouseholdTokenRepo(pool)
	for i := range maxRooms {
		mustRoom(t, pool, home, fmt.Sprint(i))
	}
	if _, err := rooms.Create(ctx, home, domain.Room{Name: "more", Source: domain.RoomPosted}); !errors.Is(err, ErrTooMany) {
		t.Errorf("room %d = %v, want ErrTooMany", maxRooms+1, err)
	}
	for i := range maxHouseholdTokens {
		if _, err := tokens.Create(ctx, home, "pi", []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tokens.Create(ctx, home, "pi", []byte("more")); !errors.Is(err, ErrTooMany) {
		t.Errorf("token %d = %v, want ErrTooMany", maxHouseholdTokens+1, err)
	}
	mustRoom(t, pool, other, "0")
	if _, err := tokens.Create(ctx, other, "pi", []byte("other")); err != nil {
		t.Errorf("another household's first token: %v", err)
	}
}

func TestDeletingARoomKeepsItsPlantsAndDropsItsSamples(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	rooms, plants, climate := NewRoomRepo(pool), NewPlantRepo(pool), NewClimateRepo(pool)
	species := mustSpecies(t, NewSpeciesRepo(pool), "monstera-deliciosa")
	hall, kept := mustRoom(t, pool, home, "Hall"), mustRoom(t, pool, home, "Kept")
	p, err := plants.Create(ctx, home, domain.Plant{
		Name: "Monty", SpeciesID: species.ID, Location: domain.Indoor, RoomID: &hall, PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	if err != nil || p.RoomID == nil || *p.RoomID != hall {
		t.Fatalf("Create = %+v, %v; want a plant in the hall", p, err)
	}
	if _, err := climate.AddSamples(ctx, home, []ClimateSample{
		{RoomID: hall, ObservedAt: invitedAt, TempC: 20}, {RoomID: kept, ObservedAt: invitedAt, TempC: 19},
	}); err != nil {
		t.Fatal(err)
	}

	if err := rooms.Delete(ctx, home, hall); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	got, err := plants.Get(ctx, home, p.ID)
	if err != nil || got.RoomID != nil || !got.Active {
		t.Errorf("the plant is now %+v, %v; want it kept, in no room", got, err)
	}
	if left, err := climate.LatestSamples(ctx, home); err != nil || len(left) != 1 || left[kept].TempC != 19 {
		t.Errorf("samples left = %+v, %v; want the other room's", left, err)
	}
	if added, err := climate.AddSamples(ctx, home, []ClimateSample{{RoomID: hall, ObservedAt: invitedAt}}); err != nil || added != 0 {
		t.Errorf("a sample for a deleted room = %d, %v; want it dropped", added, err)
	}
}

func TestOnlyTadoRoomsWithAnActivePlantAreInUse(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	rooms, plants := NewRoomRepo(pool), NewPlantRepo(pool)
	species := mustSpecies(t, NewSpeciesRepo(pool), "monstera-deliciosa")
	put := func(name string, source domain.RoomSource, plantActive ...bool) {
		t.Helper()
		r := domain.Room{Name: name, Source: source}
		if source == domain.RoomTado {
			r.TadoRoomID = name
		}
		r, err := rooms.Create(ctx, home, r)
		if err != nil {
			t.Fatal(err)
		}
		for _, active := range plantActive {
			if _, err := plants.Create(ctx, home, domain.Plant{
				Name: "in " + name, SpeciesID: species.ID, Location: domain.Indoor, RoomID: &r.ID,
				PotDiameterCM: 18, FExposure: 1, Active: active,
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	put("used", domain.RoomTado, true, true, false)
	put("empty", domain.RoomTado)
	put("only a dead plant", domain.RoomTado, false)
	put("posted", domain.RoomPosted, true)

	got, err := rooms.TadoInUse(ctx, home)
	if err != nil || len(got) != 1 || got[0].TadoRoomID != "used" {
		t.Errorf("TadoInUse = %+v, %v; want the used room, once", got, err)
	}
}

func TestHouseholdTokenUseIsRecordedHourly(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewHouseholdTokenRepo(pool)
	if _, err := repo.Create(ctx, home, "pi", []byte("hash")); err != nil {
		t.Fatal(err)
	}
	usedAt := func() *time.Time {
		t.Helper()
		got, err := repo.List(ctx, home)
		if err != nil || len(got) != 1 {
			t.Fatalf("List = %+v, %v", got, err)
		}
		return got[0].LastUsedAt
	}
	if at := usedAt(); at != nil {
		t.Errorf("a new token was last used %v", at)
	}
	for _, step := range []struct{ at, want time.Duration }{
		{0, 0}, {59 * time.Minute, 0}, {61 * time.Minute, 61 * time.Minute},
	} {
		if hh, err := repo.Household(ctx, []byte("hash"), invitedAt.Add(step.at)); err != nil || hh != home {
			t.Fatalf("Household = %v, %v", hh, err)
		}
		if at := usedAt(); at == nil || !at.Equal(invitedAt.Add(step.want)) {
			t.Errorf("after a use at +%v, last used = %v, want +%v", step.at, at, step.want)
		}
	}
	if _, err := repo.Household(ctx, []byte("other"), invitedAt); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown token = %v, want ErrNotFound", err)
	}
}

func TestAddOnceStoresARepeatedEventOnce(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	events, plants := NewCareEventRepo(pool), NewPlantRepo(pool)
	species := mustSpecies(t, NewSpeciesRepo(pool), "monstera-deliciosa")
	var ids []uuid.UUID
	for _, name := range []string{"one", "two"} {
		p, err := plants.Create(ctx, home, domain.Plant{
			Name: name, SpeciesID: species.ID, Location: domain.Indoor, PotDiameterCM: 18, FExposure: 1, Active: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
	}
	feed, water := "feed", domain.WaterSlug
	ev := domain.CareEvent{UID: uuid.New(), PlantID: ids[0], Kind: domain.Fertilize, TaskSlug: &feed, DoneAt: invitedAt, Source: "api"}

	const senders = 10
	var wg sync.WaitGroup
	got, created := make([]domain.CareEvent, senders), make([]bool, senders)
	for i := range senders {
		wg.Go(func() {
			var err error
			if got[i], created[i], err = events.AddOnce(ctx, home, ev); err != nil {
				t.Errorf("AddOnce: %v", err)
			}
		})
	}
	wg.Wait()
	news := 0
	for i := range senders {
		if created[i] {
			news++
		}
		if got[i].ID != got[0].ID || got[i].UID != ev.UID {
			t.Errorf("sender %d was given event %d, the first %d", i, got[i].ID, got[0].ID)
		}
	}
	if list, err := events.History(ctx, home, ids[0]); err != nil || len(list) != 1 || news != 1 {
		t.Errorf("history = %+v, %v, %d created; want one event, created once", list, err, news)
	}

	other := ev
	other.Kind, other.TaskSlug = domain.Water, &water
	if _, _, err := events.AddOnce(ctx, home, other); !errors.Is(err, ErrConflict) {
		t.Errorf("the id again for another task = %v, want ErrConflict", err)
	}
	other = ev
	other.PlantID = ids[1]
	if _, isNew, err := events.AddOnce(ctx, home, other); err != nil || !isNew {
		t.Errorf("the id on another plant: created %v, %v; want a new event", isNew, err)
	}

	for range 2 {
		if err := events.VoidUID(ctx, home, ids[0], ev.UID); err != nil {
			t.Fatalf("VoidUID: %v", err)
		}
	}
	replay, isNew, err := events.AddOnce(ctx, home, ev)
	if err != nil || isNew || replay.VoidedAt == nil {
		t.Errorf("a repeat after undoing = %+v, %v, %v; want the undone event", replay, isNew, err)
	}
	if list, err := events.History(ctx, home, ids[0]); err != nil || len(list) != 0 {
		t.Errorf("history after undoing = %+v, %v; want none", list, err)
	}
}
