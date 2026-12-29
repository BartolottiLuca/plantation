package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/google/uuid"
)

var testNow = time.Date(2026, time.September, 16, 12, 0, 0, 0, time.UTC)

func fixtureSpecies() domain.Species {
	return domain.Species{
		Slug:             "monstera-deliciosa",
		CommonName:       "Swiss cheese plant",
		ScientificName:   "Monstera deliciosa",
		Kc:               0.7,
		Substrate:        domain.Peat,
		MAD:              0.5,
		BaseIntervalDays: 7,
		MinIntervalDays:  3,
		MaxIntervalDays:  21,
		DormancyFactor:   1,
		Tasks: []domain.SpeciesTask{
			{Slug: "prune", Kind: domain.Prune, Label: "Prune", IntervalDays: 90},
			{Slug: "fertilize", Kind: domain.Fertilize, Label: "Fertilize", IntervalDays: 30},
			{Slug: "repot", Kind: domain.Repot, Label: "Repot", IntervalDays: 730},
		},
	}
}

func speciesEdit(slug string) string { return "/species/" + speciesID(slug).String() + "/edit" }
func plantWith(slug string) string   { return "/plants/new?species=" + speciesID(slug).String() }

func testUI(t *testing.T, extra func(*memDB, *Server)) (*Server, *memDB, *http.ServeMux) {
	t.Helper()
	clock := &care.NoopClock{Instant: testNow}
	db := newMem(clock)
	db.addSpecies(fixtureSpecies())
	rooms := newMemRooms()
	s := NewServer(Server{
		Actor:   headerActor,
		Plants:  db,
		Species: memSpecies{db},
		Events:  db,
		Clock:   clock,
		Rooms:   rooms,
		Climate: rooms,
		Tokens:  &memTokens{},
		Drafts:  &fakeDrafts{},
		// Room for a draft or two: fakeDrafts holds nobody to it.
		DraftBudgetMicros: 1_000_000,
		Targets:           memTargets{hhA: secretWebhook, hhB: secretWebhook},
	})
	if extra != nil {
		extra(db, s)
	}
	mux := http.NewServeMux()
	s.Register(mux)
	return s, db, mux
}

func validPlantForm(name string) url.Values {
	return url.Values{
		"name":            {name},
		"species_id":      {speciesID("monstera-deliciosa").String()},
		"location":        {"indoor"},
		"place":           {"kitchen"},
		"pot_diameter_cm": {"18"},
		"f_exposure":      {"1.0"},
		"f_rain":          {"0.0"},
	}
}

func doPOST(t *testing.T, h http.Handler, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return doPOSTHdr(t, h, path, form, nil)
}

func doGETAs(t *testing.T, h http.Handler, hh domain.HouseholdID, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set(actAsHeader, hh.String())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func doPOSTAs(t *testing.T, h http.Handler, hh domain.HouseholdID, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return doPOSTHdr(t, h, path, form, as(hh))
}

func doPOSTHdr(t *testing.T, h http.Handler, path string, form url.Values, hdr http.Header) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(http.MethodPost, path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func html(rec *httptest.ResponseRecorder) string {
	return rec.Body.String()
}

func assertStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d\nbody:\n%s", rec.Code, want, html(rec))
	}
}

func assertContains(t *testing.T, rec *httptest.ResponseRecorder, needles ...string) {
	t.Helper()
	body := html(rec)
	for _, n := range needles {
		if !strings.Contains(body, n) {
			t.Fatalf("body missing %q\n%s", n, body)
		}
	}
}

func assertNotContains(t *testing.T, rec *httptest.ResponseRecorder, needles ...string) {
	t.Helper()
	body := html(rec)
	for _, n := range needles {
		if strings.Contains(body, n) {
			t.Fatalf("body unexpectedly contains %q\n%s", n, body)
		}
	}
}

func assertNoExternalAssets(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.ToLower(html(rec))
	for _, n := range []string{"http://", "https://", "unpkg", "jsdelivr", "cdn."} {
		if strings.Contains(body, n) {
			t.Fatalf("rendered HTML has external asset ref %q", n)
		}
	}
}

func mustCreate(t *testing.T, db *memDB, p domain.Plant) domain.Plant {
	t.Helper()
	return mustCreateIn(t, db, hhA, p)
}

func mustCreateIn(t *testing.T, db *memDB, hh domain.HouseholdID, p domain.Plant) domain.Plant {
	t.Helper()
	got, err := db.Create(context.Background(), hh, p)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestDashboardEmptyState(t *testing.T) {
	_, _, mux := testUI(t, nil)
	rec := doGET(t, mux, "/")
	assertStatus(t, rec, http.StatusOK)
	assertNoIndex(t, rec)
	assertContains(t, rec, "No plants yet", "/plants/new", "Dashboard", "Plants", "Add")
	assertNoExternalAssets(t, rec)
}

func TestDashboardGroupsOverdueTodayUpcoming(t *testing.T) {
	acquired := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	_, db, mux := testUI(t, nil)
	overdue := mustCreate(t, db, domain.Plant{
		Name: "Overdue Fern", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true, AcquiredAt: &acquired,
	})
	due := mustCreate(t, db, domain.Plant{
		Name: "Due Today Ivy", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	up := mustCreate(t, db, domain.Plant{
		Name: "Upcoming Fig", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	if _, err := db.Add(context.Background(), hhA, domain.CareEvent{
		PlantID: due.ID, Kind: domain.Water, DoneAt: time.Date(2026, time.September, 9, 9, 0, 0, 0, time.UTC), Source: "web",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Add(context.Background(), hhA, domain.CareEvent{
		PlantID: up.ID, Kind: domain.Water, DoneAt: time.Date(2026, time.September, 14, 9, 0, 0, 0, time.UTC), Source: "web",
	}); err != nil {
		t.Fatal(err)
	}

	rec := doGET(t, mux, "/")
	assertStatus(t, rec, http.StatusOK)
	body := html(rec)
	overdueAt := strings.Index(body, "Overdue Fern")
	todayAt := strings.Index(body, "Due Today Ivy")
	upAt := strings.Index(body, "Upcoming Fig")
	if overdueAt < 0 || todayAt < 0 || upAt < 0 {
		t.Fatalf("missing grouped plants\n%s", body)
	}
	if overdueAt >= todayAt || todayAt >= upAt {
		t.Fatalf("expected overdue, due today, upcoming order")
	}
	assertContains(t, rec, "Overdue", "Due today", "Coming up", overdue.ID.String())
}

func TestPlantListAndDetailNoEnvironment(t *testing.T) {
	acquired := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	_, db, mux := testUI(t, nil)
	p := mustCreate(t, db, domain.Plant{
		Name: "Hallway Monstera", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		Place: "hall", PotDiameterCM: 18, FExposure: 1, Active: true, AcquiredAt: &acquired,
	})

	list := doGET(t, mux, "/plants")
	assertStatus(t, list, http.StatusOK)
	assertNoIndex(t, list)
	assertContains(t, list, "Hallway Monstera", "Swiss cheese plant", "Overdue")

	rec := doGET(t, mux, "/plants/"+p.ID.String())
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Hallway Monstera", "No environment data", "base_interval",
		"Capacity", "Deficit", "Threshold", "Mean ETc", "Effective rain",
		"Deferred", "Clamped by", "Outdoor stale", "Indoor stale", "Mode")
	assertNoExternalAssets(t, rec)
}

func TestRetiredSpeciesStillUsable(t *testing.T) {
	_, db, mux := testUI(t, func(db *memDB, _ *Server) {
		sp := fixtureSpecies()
		sp.Slug = "retired-fern"
		sp.CommonName = "Retired fern"
		sp.ScientificName = "Fernus retired"
		sp.Retired = true
		db.addSpecies(sp)
	})
	p := mustCreate(t, db, domain.Plant{
		Name: "Old Fern", SpeciesID: speciesID("retired-fern"), Location: domain.Indoor,
		PotDiameterCM: 16, FExposure: 1, Active: true,
	})

	neu := doGET(t, mux, "/plants/new")
	assertStatus(t, neu, http.StatusOK)
	assertNotContains(t, neu, speciesID("retired-fern").String())

	detail := doGET(t, mux, "/plants/"+p.ID.String())
	assertStatus(t, detail, http.StatusOK)
	assertContains(t, detail, "Old Fern", "retired", "Retired fern")

	edit := doGET(t, mux, "/plants/"+p.ID.String()+"/edit")
	assertStatus(t, edit, http.StatusOK)
	assertContains(t, edit, speciesID("retired-fern").String(), "Retired fern")
}

func TestActionQueryPreselectsWater(t *testing.T) {
	_, db, mux := testUI(t, nil)
	p := mustCreate(t, db, domain.Plant{
		Name: "Link Plant", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	rec := doGET(t, mux, "/plants/"+p.ID.String()+"?action=water")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, `data-preselected="water"`, "preselected")
}

func TestCreateEditDeletePlant(t *testing.T) {
	_, _, mux := testUI(t, nil)

	bad := doPOST(t, mux, "/plants/new", url.Values{"name": {""}, "location": {"indoor"}})
	assertStatus(t, bad, http.StatusBadRequest)
	assertContains(t, bad, "Name is required")

	created := doPOST(t, mux, "/plants/new", validPlantForm("Basil"))
	assertStatus(t, created, http.StatusSeeOther)
	loc := created.Header().Get("Location")
	if !strings.HasPrefix(loc, "/plants/") {
		t.Fatalf("create Location = %q", loc)
	}

	detail := doGET(t, mux, loc)
	assertStatus(t, detail, http.StatusOK)
	assertContains(t, detail, "Basil")

	editGET := doGET(t, mux, loc+"/edit")
	assertStatus(t, editGET, http.StatusOK)
	assertContains(t, editGET, "Basil", "Advanced", "Sheltered", "Indoor or under eaves")

	form := validPlantForm("Basil II")
	edited := doPOST(t, mux, loc+"/edit", form)
	assertStatus(t, edited, http.StatusSeeOther)
	assertContains(t, doGET(t, mux, loc), "Basil II")

	del := doPOST(t, mux, loc+"/delete", nil)
	assertStatus(t, del, http.StatusSeeOther)
	list := doGET(t, mux, "/plants")
	assertNotContains(t, list, "Basil II")
	gone := doGET(t, mux, loc)
	assertStatus(t, gone, http.StatusNotFound)
}

func createdPlant(t *testing.T, db *memDB, rec *httptest.ResponseRecorder) domain.Plant {
	t.Helper()
	assertStatus(t, rec, http.StatusSeeOther)
	id, err := uuid.Parse(strings.TrimPrefix(rec.Header().Get("Location"), "/plants/"))
	if err != nil {
		t.Fatalf("create Location = %q: %v", rec.Header().Get("Location"), err)
	}
	p, err := db.Get(context.Background(), hhA, id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// The defect this pins: with nothing logged, the schedule used to restart from
// today on every read, so a new plant was "due in 7 days" forever.
func TestAddedPlantComesDueWithNothingLogged(t *testing.T) {
	s, db, mux := testUI(t, nil)
	p := createdPlant(t, db, doPOST(t, mux, "/plants/new", validPlantForm("Basil")))
	if p.AcquiredAt == nil || !p.AcquiredAt.Equal(testNow) {
		t.Fatalf("acquired_at = %v, want the server clock %s", p.AcquiredAt, testNow)
	}
	if got := db.eventsOf(p.ID); len(got) != 0 {
		t.Fatalf("events = %+v, want none for a plant added with today as its last watering", got)
	}

	clock := s.Clock.(*care.NoopClock)
	tests := []struct {
		daysLater int
		want      []string
	}{
		{0, []string{"every 7 days — due in 7 days", "Fertilize — due in 30 days"}},
		{6, []string{"every 7 days — due in 1 days"}},
		{7, []string{"every 7 days — due today"}},
		{8, []string{"every 7 days — overdue"}},
		{30, []string{"Fertilize — due today"}},
		{31, []string{"Fertilize — overdue", "Prune — due in 59 days"}},
	}
	for _, tc := range tests {
		clock.Instant = testNow.AddDate(0, 0, tc.daysLater)
		rec := doGET(t, mux, "/plants/"+p.ID.String())
		assertStatus(t, rec, http.StatusOK)
		for _, want := range tc.want {
			if !strings.Contains(html(rec), want) {
				t.Errorf("%d days after adding: detail lacks %q", tc.daysLater, want)
			}
		}
	}
	clock.Instant = testNow.AddDate(0, 0, 8)
	dash := html(doGET(t, mux, "/"))
	overdueAt, basilAt := strings.Index(dash, `id="overdue-heading"`), strings.Index(dash, "Basil")
	if overdueAt < 0 || basilAt < overdueAt {
		t.Errorf("8 days after adding, Basil is not under Overdue on the dashboard\n%s", dash)
	}
}

func TestAddPlantLastWatered(t *testing.T) {
	today := domain.TodayIn(testNow, time.UTC)
	tests := []struct {
		name      string
		value     string
		wantErr   string
		wantWater *domain.Date
	}{
		{name: "blank", value: ""},
		{name: "today", value: today.String()},
		{name: "five days ago", value: today.AddDays(-5).String(), wantWater: ptr(today.AddDays(-5))},
		{name: "a year ago", value: today.AddDays(-365).String(), wantWater: ptr(today.AddDays(-365))},
		{name: "more than a year ago", value: today.AddDays(-366).String(), wantErr: "Last watered must be within the last year"},
		{name: "tomorrow", value: today.AddDays(1).String(), wantErr: "Last watered cannot be in the future"},
		{name: "not a date", value: "16/09/2026", wantErr: "Enter a date as YYYY-MM-DD"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, db, mux := testUI(t, nil)
			form := validPlantForm("Basil")
			form.Set("last_watered", tc.value)
			rec := doPOST(t, mux, "/plants/new", form)
			if tc.wantErr != "" {
				assertStatus(t, rec, http.StatusBadRequest)
				assertContains(t, rec, tc.wantErr, `value="`+tc.value+`"`)
				if n := len(db.plants); n != 0 {
					t.Fatalf("%d plants created from a rejected form", n)
				}
				return
			}
			p := createdPlant(t, db, rec)
			events := db.eventsOf(p.ID)
			if tc.wantWater == nil {
				if len(events) != 0 {
					t.Fatalf("events = %+v, want none", events)
				}
				return
			}
			if len(events) != 1 {
				t.Fatalf("events = %+v, want one watering", events)
			}
			e := events[0]
			if e.Kind != domain.Water || e.TaskSlug == nil || *e.TaskSlug != domain.WaterSlug ||
				domain.TodayIn(e.DoneAt, time.UTC) != *tc.wantWater || e.VoidedAt != nil {
				t.Fatalf("event = %+v, want a water event on %s", e, tc.wantWater)
			}
		})
	}
}

func TestLastWateredStartsTheScheduleAndShowsInHistory(t *testing.T) {
	_, db, mux := testUI(t, nil)
	form := validPlantForm("Basil")
	tenDaysAgo := domain.TodayIn(testNow, time.UTC).AddDays(-10)
	form.Set("last_watered", tenDaysAgo.String())
	p := createdPlant(t, db, doPOST(t, mux, "/plants/new", form))

	rec := doGET(t, mux, "/plants/"+p.ID.String())
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "every 7 days — overdue", tenDaysAgo.String(), "Fertilize — due in 30 days")
}

func TestLastWateredOnlyOnTheAddForm(t *testing.T) {
	_, db, mux := testUI(t, nil)
	today := domain.TodayIn(testNow, time.UTC)
	neu := doGET(t, mux, "/plants/new")
	assertStatus(t, neu, http.StatusOK)
	assertContains(t, neu, `name="last_watered"`, `value="`+today.String()+`"`,
		`max="`+today.String()+`"`, `min="`+today.AddDays(-365).String()+`"`)

	p := createdPlant(t, db, doPOST(t, mux, "/plants/new", validPlantForm("Basil")))
	assertNotContains(t, doGET(t, mux, "/plants/"+p.ID.String()+"/edit"), `name="last_watered"`)
	bad := validPlantForm("")
	assertNotContains(t, doPOST(t, mux, "/plants/"+p.ID.String()+"/edit", bad), `name="last_watered"`)
}

func ptr[T any](v T) *T { return &v }

func TestCreateOutdoorInGroundPlant(t *testing.T) {
	// fixtureSpecies() already declares a repot task; this test's whole point
	// is proving an in-ground plant never gets it scheduled (SPEC §7.1).
	_, db, mux := testUI(t, nil)
	form := validPlantForm("Lavender")
	form.Set("location", "outdoor")
	form.Set("container", "ground")
	form.Del("pot_diameter_cm")
	form.Set("f_rain", "0.9")
	form.Set("f_exposure", "1.3")
	created := doPOST(t, mux, "/plants/new", form)
	assertStatus(t, created, http.StatusSeeOther)
	rows, err := db.List(context.Background(), hhA)
	if err != nil {
		t.Fatal(err)
	}
	var p domain.Plant
	for _, row := range rows {
		if row.Plant.Name == "Lavender" {
			p = row.Plant
		}
	}
	if !p.InGround || p.PotDiameterCM != 0 || p.Location != domain.Outdoor {
		t.Fatalf("plant = %+v", p)
	}
	loc := created.Header().Get("Location")
	detail := doGET(t, mux, loc)
	assertContains(t, detail, "Lavender", "in the ground", "90.0 mm")
	assertNotContains(t, detail, "Repot")
	edit := doGET(t, mux, loc+"/edit")
	assertContains(t, edit, `value="ground" checked`)
}

func TestInGroundRejectedIndoors(t *testing.T) {
	_, _, mux := testUI(t, nil)
	form := validPlantForm("Nope")
	form.Set("container", "ground")
	rec := doPOST(t, mux, "/plants/new", form)
	assertStatus(t, rec, http.StatusBadRequest)
	assertContains(t, rec, "only for outdoor")
}

func TestCarePostHTMXFragmentAndVoid(t *testing.T) {
	acquired := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	_, db, mux := testUI(t, nil)
	p := mustCreate(t, db, domain.Plant{
		Name: "Water Me", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true, AcquiredAt: &acquired,
	})

	full := doPOST(t, mux, "/plants/"+p.ID.String()+"/care/water", nil)
	assertStatus(t, full, http.StatusSeeOther)
	assertNoIndex(t, full)

	detail := doGET(t, mux, "/plants/"+p.ID.String())
	assertContains(t, detail, "Water · 2026-09-16 · web", "Undo")

	hx := doPOSTHdr(t, mux, "/plants/"+p.ID.String()+"/care/water", nil, http.Header{"HX-Request": {"true"}})
	assertStatus(t, hx, http.StatusOK)
	assertNoIndex(t, hx)
	if strings.Contains(html(hx), "<html") || strings.TrimSpace(html(hx)) != "" {
		t.Fatalf("HTMX care POST should return an empty fragment, got %q", html(hx))
	}

	events, err := db.History(context.Background(), hhA, p.ID)
	if err != nil || len(events) < 2 {
		t.Fatalf("events = %+v err=%v", events, err)
	}
	voidID := events[len(events)-1].ID
	voidHX := doPOSTHdr(t, mux, "/events/"+itoa(voidID)+"/void", url.Values{"plant_id": {p.ID.String()}}, http.Header{"HX-Request": {"true"}})
	assertStatus(t, voidHX, http.StatusOK)
	if strings.TrimSpace(html(voidHX)) != "" {
		t.Fatalf("void fragment = %q", html(voidHX))
	}

	voidFull := doPOST(t, mux, "/events/"+itoa(events[0].ID)+"/void", url.Values{"plant_id": {p.ID.String()}})
	assertStatus(t, voidFull, http.StatusSeeOther)

	after := doGET(t, mux, "/plants/"+p.ID.String())
	assertNotContains(t, after, "Undo")
}

func TestMutationsArePOSTOnly(t *testing.T) {
	_, db, mux := testUI(t, nil)
	p := mustCreate(t, db, domain.Plant{
		Name: "Stay", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	ev, err := db.Add(context.Background(), hhA, domain.CareEvent{
		PlantID: p.ID, Kind: domain.Water, DoneAt: testNow, Source: "web",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/plants/" + p.ID.String() + "/delete",
		"/plants/" + p.ID.String() + "/care/water",
		"/events/" + itoa(ev.ID) + "/void",
	} {
		rec := doGET(t, mux, path)
		if rec.Code == http.StatusOK || rec.Code == http.StatusSeeOther {
			t.Fatalf("GET %s mutated or rendered success, status %d", path, rec.Code)
		}
	}
	got, err := db.Get(context.Background(), hhA, p.ID)
	if err != nil || !got.Active {
		t.Fatalf("GET delete must not deactivate plant: %+v %v", got, err)
	}
	latest, err := db.LatestByKind(context.Background(), hhA, p.ID)
	if err != nil || len(latest) != 1 {
		t.Fatalf("GET care/void must not change events: %+v %v", latest, err)
	}
}

func TestWriteTokenRequiredOnPOST(t *testing.T) {
	clock := &care.NoopClock{Instant: testNow}
	db := newMem(clock)
	db.addSpecies(fixtureSpecies())
	s := NewServer(Server{
		Actor:      headerActor,
		Plants:     db,
		Rooms:      newMemRooms(),
		Climate:    newMemRooms(),
		Tokens:     &memTokens{},
		Species:    memSpecies{db},
		Events:     db,
		Clock:      clock,
		Targets:    memTargets{hhA: secretWebhook, hhB: secretWebhook},
		WriteToken: "secret",
	})
	mux := http.NewServeMux()
	s.Register(mux)

	open := doGET(t, mux, "/")
	assertStatus(t, open, http.StatusOK)

	denied := doPOST(t, mux, "/plants/new", validPlantForm("Nope"))
	assertStatus(t, denied, http.StatusUnauthorized)
	assertNoIndex(t, denied)

	ok := doPOSTHdr(t, mux, "/plants/new", validPlantForm("Authed"), http.Header{"Authorization": {"Bearer secret"}})
	assertStatus(t, ok, http.StatusSeeOther)
}

func TestDigestFailedBanner(t *testing.T) {
	_, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.LastDigestFailed = func(context.Context, domain.HouseholdID) bool { return true }
	})
	rec := doGET(t, mux, "/")
	assertStatus(t, rec, http.StatusOK)
	assertContains(t, rec, "Last digest failed")
}

func TestPlantFormOffersTheHouseholdsRooms(t *testing.T) {
	s, db, mux := testUI(t, nil)
	rooms := s.Rooms.(*memRooms)
	none := doGET(t, mux, "/plants/new")
	assertStatus(t, none, http.StatusOK)
	assertContains(t, none, `href="/settings/rooms"`)
	assertNotContains(t, none, `name="room_id"`)

	living := rooms.add(hhA, "Living room", "")
	theirs := rooms.add(hhB, "Attic", "")
	picked := func(r domain.Room) string { return `value="` + r.ID.String() + `" selected` }
	assertContains(t, doGET(t, mux, "/plants/new"), `name="room_id"`, picked(living))
	hall := rooms.add(hhA, "Hall", "7")
	two := doGET(t, mux, "/plants/new")
	assertContains(t, two, "Living room", "Hall")
	assertNotContains(t, two, picked(living), picked(hall), "Attic")

	form := validPlantForm("Basil")
	form.Set("room_id", hall.ID.String())
	assertStatus(t, doPOST(t, mux, "/plants/new", form), http.StatusSeeOther)
	rows, err := db.List(context.Background(), hhA)
	if err != nil || len(rows) != 1 || rows[0].Plant.RoomID == nil || *rows[0].Plant.RoomID != hall.ID {
		t.Fatalf("plants = %+v, %v; want Basil in the hall", rows, err)
	}
	edit := "/plants/" + rows[0].Plant.ID.String() + "/edit"
	assertContains(t, doGET(t, mux, edit), picked(hall))

	for name, id := range map[string]string{"another household's": theirs.ID.String(), "a made-up": uuid.NewString(), "a malformed": "7"} {
		form.Set("room_id", id)
		rec := doPOST(t, mux, edit, form)
		if rec.Code != http.StatusBadRequest || !strings.Contains(html(rec), "Unknown room") {
			t.Errorf("%s room = %d, want 400 and Unknown room", name, rec.Code)
		}
	}
	form.Set("room_id", "")
	assertStatus(t, doPOST(t, mux, edit, form), http.StatusSeeOther)
	if p, _ := db.Get(context.Background(), hhA, rows[0].Plant.ID); p.RoomID != nil {
		t.Errorf("room after choosing none = %v", p.RoomID)
	}
}

func TestStaticAssetsAreLocalAndNoIndex(t *testing.T) {
	_, _, mux := testUI(t, nil)
	css := doGET(t, mux, "/static/style.css")
	assertStatus(t, css, http.StatusOK)
	assertNoIndex(t, css)
	assertContains(t, css, "color-scheme: dark")
	js := doGET(t, mux, "/static/htmx.min.js")
	assertStatus(t, js, http.StatusOK)
	assertContains(t, js, "htmx")
	page := doGET(t, mux, "/plants/new")
	assertContains(t, page, `src="/static/htmx.min.js?v=dev"`, `href="/static/style.css?v=dev"`, `name="color-scheme"`, "In the ground")
	assertNoExternalAssets(t, page)
}

func TestEveryPageIsTitledSillgrove(t *testing.T) {
	d := &fakeDrafter{gate: make(chan struct{}), res: draftedResult(species.ConfidenceHigh)}
	t.Cleanup(func() { close(d.gate) })
	_, db, mux := speciesUI(t, d)
	plant := "/plants/" + thirstyPlant(t, db).ID.String()
	pendingDraft := location(t, startDraft(t, mux, askForm()))

	for _, path := range []string{
		"/",
		"/plants",
		"/plants/new",
		plant,
		plant + "/edit",
		"/species",
		"/species/new",
		"/species/new?manual=1",
		pendingDraft,
		speciesEdit("monstera-deliciosa"),
		"/settings/tado",
		"/settings/diagnostics",
	} {
		t.Run(path, func(t *testing.T) {
			rec := doGET(t, mux, path)
			assertStatus(t, rec, http.StatusOK)
			_, rest, _ := strings.Cut(html(rec), "<title>")
			title, _, _ := strings.Cut(rest, "</title>")
			if !strings.HasSuffix(title, " · Sillgrove") {
				t.Errorf("title = %q, want it to end in \" · Sillgrove\"", title)
			}
			assertContains(t, rec, `<p class="brand">Sillgrove</p>`)
		})
	}
}

func TestRegisterDoesNotShadowHealth(t *testing.T) {
	_, _, mux := testUI(t, nil)
	RegisterHealth(mux, nil)
	rec := doGET(t, mux, "/healthz")
	assertStatus(t, rec, http.StatusOK)
	assertNoIndex(t, rec)
}

func TestUnknownPlantIs404(t *testing.T) {
	_, _, mux := testUI(t, nil)
	rec := doGET(t, mux, "/plants/"+uuid.New().String())
	assertStatus(t, rec, http.StatusNotFound)
	assertNoIndex(t, rec)
}

func TestInvalidCareKind(t *testing.T) {
	_, db, mux := testUI(t, nil)
	p := mustCreate(t, db, domain.Plant{
		Name: "X", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	rec := doPOST(t, mux, "/plants/"+p.ID.String()+"/care/dance", nil)
	assertStatus(t, rec, http.StatusBadRequest)
}

func itoa(n int64) string {
	return strconv.FormatInt(n, 10)
}
