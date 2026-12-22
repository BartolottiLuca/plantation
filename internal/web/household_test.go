package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/climate/tado"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

type route struct {
	method, path string
	form         url.Values
}

func (rt route) String() string { return rt.method + " " + rt.path }

func (rt route) do(t *testing.T, h http.Handler, hh domain.HouseholdID) *httptest.ResponseRecorder {
	t.Helper()
	if rt.method == http.MethodGet {
		return doGETAs(t, h, hh, rt.path)
	}
	return doPOSTAs(t, h, hh, rt.path, rt.form)
}

// scopedRoutes is every route Register mounts, with ids that exist.
func scopedRoutes(plantID uuid.UUID, eventID int64) []route {
	p := "/plants/" + plantID.String()
	return []route{
		{"GET", "/", nil},
		{"GET", "/plants", nil},
		{"GET", "/plants/new", nil},
		{"POST", "/plants/new", validPlantForm("Fresh")},
		{"GET", p, nil},
		{"GET", p + "/edit", nil},
		{"POST", p + "/edit", validPlantForm("Renamed")},
		{"POST", p + "/care/water", nil},
		{"POST", p + "/tasks/water", url.Values{"enabled": {"1"}}},
		{"POST", "/events/" + itoa(eventID) + "/void", nil},
		{"POST", p + "/delete", nil},
		{"GET", "/species", nil},
		{"GET", "/species/new", nil},
		{"POST", "/species/new", manualSpeciesForm()},
		{"POST", "/species/draft", askForm()},
		{"GET", "/drafts/0123456789abcdef0123456789abcdef", nil},
		{"GET", "/species/monstera-deliciosa/edit", nil},
		{"POST", "/species/monstera-deliciosa/edit", url.Values{}},
		{"GET", "/settings/household", nil},
		{"POST", "/settings/household", householdSettingsForm()},
		{"POST", "/settings/household/webhook", url.Values{"webhook": {secretWebhook}}},
		{"POST", "/settings/household/webhook/delete", nil},
		{"GET", "/settings/tado", nil},
		{"POST", "/settings/tado", nil},
		{"GET", "/settings/tado/status", nil},
		{"GET", "/settings/diagnostics", nil},
		{"POST", "/settings/test-notification", nil},
	}
}

func TestEveryRouteButHealthAndStaticResolvesTheHouseholdOnce(t *testing.T) {
	var calls atomic.Int32
	_, db, mux := testUI(t, func(db *memDB, s *Server) {
		s.Tasks = newMemTasks(db)
		s.Settings = memHouseholds{}
		s.Household = func(r *http.Request) (domain.Household, error) {
			calls.Add(1)
			return headerHousehold(r)
		}
	})
	RegisterHealth(mux, nil)
	p := thirstyPlant(t, db)
	ev, err := db.Add(context.Background(), hhA, domain.CareEvent{PlantID: p.ID, Kind: domain.Water, DoneAt: testNow, Source: "web"})
	if err != nil {
		t.Fatal(err)
	}

	for _, rt := range scopedRoutes(p.ID, ev.ID) {
		calls.Store(0)
		rec := rt.do(t, mux, hhA)
		if rec.Code == http.StatusMethodNotAllowed || rec.Code == http.StatusInternalServerError {
			t.Errorf("%s = %d", rt, rec.Code)
		}
		if n := calls.Load(); n != 1 {
			t.Errorf("%s resolved the household %d times, want 1", rt, n)
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/version", "/static/style.css"} {
		calls.Store(0)
		assertStatus(t, doGET(t, mux, path), http.StatusOK)
		if n := calls.Load(); n != 0 {
			t.Errorf("GET %s resolved the household %d times, want 0", path, n)
		}
	}
}

func TestAResolverErrorIsA500BeforeAnythingHappens(t *testing.T) {
	drafter := &fakeDrafter{}
	_, db, mux := testUI(t, func(db *memDB, s *Server) {
		s.Tasks = newMemTasks(db)
		s.Drafter = drafter
		s.Household = func(*http.Request) (domain.Household, error) {
			return domain.Household{}, errors.New("no session")
		}
	})
	p := thirstyPlant(t, db)
	ev, err := db.Add(context.Background(), hhA, domain.CareEvent{PlantID: p.ID, Kind: domain.Water, DoneAt: testNow, Source: "web"})
	if err != nil {
		t.Fatal(err)
	}
	plantsBefore, eventsBefore := snapshotPlants(db), db.eventsOf(p.ID)

	for _, rt := range scopedRoutes(p.ID, ev.ID) {
		rec := rt.do(t, mux, hhA)
		assertStatus(t, rec, http.StatusInternalServerError)
		assertNoIndex(t, rec)
	}
	if !reflect.DeepEqual(plantsBefore, snapshotPlants(db)) || !reflect.DeepEqual(eventsBefore, db.eventsOf(p.ID)) {
		t.Error("a request whose household could not be resolved changed data")
	}
	if drafter.callCount() != 0 {
		t.Error("a request whose household could not be resolved started a draft")
	}
}

func TestNewServerRequiresAHouseholdResolver(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("NewServer without Household did not panic")
		}
	}()
	NewServer(Server{Clock: &care.NoopClock{Instant: testNow}})
}

func snapshotPlants(db *memDB) map[uuid.UUID]domain.Plant {
	db.mu.Lock()
	defer db.mu.Unlock()
	out := make(map[uuid.UUID]domain.Plant, len(db.plants))
	for id, p := range db.plants {
		out[id] = p
	}
	return out
}

type householdState struct {
	plant  domain.Plant
	events []domain.CareEvent
	tasks  []store.CareTask
	draft  draftJob
}

// TestAnotherHouseholdsIDIsNotFound covers every SPEC §11 route that takes an
// id: the answer to B's id from A is the answer to an id that does not exist.
func TestAnotherHouseholdsIDIsNotFound(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	var tasks *memTasks
	s, db, mux := testUI(t, func(db *memDB, s *Server) {
		tasks = newMemTasks(db)
		s.Tasks = tasks
		s.Drafter = &fakeDrafter{gate: gate, res: draftedResult(species.ConfidenceHigh)}
	})
	ctx := context.Background()

	mustCreateIn(t, db, hhA, domain.Plant{
		Name: "Alpha Fern", SpeciesSlug: "monstera-deliciosa", Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	bPlant := mustCreateIn(t, db, hhB, domain.Plant{
		Name: "Beta Fig", SpeciesSlug: "monstera-deliciosa", Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})
	bEvent, err := db.Add(ctx, hhB, domain.CareEvent{PlantID: bPlant.ID, Kind: domain.Water, DoneAt: testNow, Source: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tasks.Upsert(ctx, hhB, store.CareTask{PlantID: bPlant.ID, TaskSlug: "fertilize", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	bDraft := location(t, doPOSTAs(t, mux, hhB, "/species/draft", askForm()))
	bDraftID := bDraft[len("/drafts/"):]

	stateOfB := func() householdState {
		t.Helper()
		p, err := db.Get(ctx, hhB, bPlant.ID)
		if err != nil {
			t.Fatalf("B's plant: %v", err)
		}
		rows, err := tasks.List(ctx, hhB, bPlant.ID)
		if err != nil {
			t.Fatalf("B's tasks: %v", err)
		}
		job, ok := s.drafts.get(hhB, bDraftID)
		if !ok {
			t.Fatal("B's draft is gone")
		}
		return householdState{plant: p, events: db.eventsOf(bPlant.ID), tasks: rows, draft: job}
	}
	before := stateOfB()

	plantRoutes := func(id string) []route {
		p := "/plants/" + id
		return []route{
			{"GET", p, nil},
			{"GET", p + "/edit", nil},
			{"POST", p + "/edit", validPlantForm("Taken")},
			{"POST", p + "/delete", nil},
			{"POST", p + "/care/water", nil},
			{"POST", p + "/tasks/fertilize", url.Values{"enabled": {"1"}, "interval_days": {"3"}}},
		}
	}
	foreign := append(plantRoutes(bPlant.ID.String()),
		route{"POST", "/events/" + itoa(bEvent.ID) + "/void", nil},
		route{"GET", bDraft, nil},
	)
	absent := append(plantRoutes(uuid.NewString()),
		route{"POST", "/events/" + strconv.Itoa(1<<30) + "/void", nil},
		route{"GET", "/drafts/0123456789abcdef0123456789abcdef", nil},
	)

	for i, rt := range foreign {
		t.Run(rt.String(), func(t *testing.T) {
			got := rt.do(t, mux, hhA)
			want := absent[i].do(t, mux, hhA)
			assertStatus(t, want, http.StatusNotFound)
			assertStatus(t, got, http.StatusNotFound)
			if got.Body.String() != want.Body.String() {
				t.Errorf("body for another household's id = %q, for a missing id = %q", got.Body.String(), want.Body.String())
			}
		})
	}

	if after := stateOfB(); !reflect.DeepEqual(before, after) {
		t.Errorf("household A's requests changed B's data:\nbefore %+v\nafter  %+v", before, after)
	}
	assertStatus(t, doGETAs(t, mux, hhB, "/plants/"+bPlant.ID.String()), http.StatusOK)
	assertStatus(t, doGETAs(t, mux, hhB, bDraft), http.StatusOK)
}

func TestDashboardAndPlantListShowOnlyTheirHousehold(t *testing.T) {
	_, db, mux := testUI(t, nil)
	acquired := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	a := mustCreateIn(t, db, hhA, domain.Plant{
		Name: "Alpha Fern", SpeciesSlug: "monstera-deliciosa", Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true, AcquiredAt: &acquired,
	})
	b := mustCreateIn(t, db, hhB, domain.Plant{
		Name: "Beta Fig", SpeciesSlug: "monstera-deliciosa", Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true, AcquiredAt: &acquired,
	})

	for _, path := range []string{"/", "/plants"} {
		forA := doGETAs(t, mux, hhA, path)
		assertStatus(t, forA, http.StatusOK)
		assertContains(t, forA, "Alpha Fern", a.ID.String())
		assertNotContains(t, forA, "Beta Fig", b.ID.String())

		forB := doGETAs(t, mux, hhB, path)
		assertStatus(t, forB, http.StatusOK)
		assertContains(t, forB, "Beta Fig", b.ID.String())
		assertNotContains(t, forB, "Alpha Fern", a.ID.String())
	}
}

func TestNewPlantJoinsTheRequestsHousehold(t *testing.T) {
	_, db, mux := testUI(t, nil)
	assertStatus(t, doPOSTAs(t, mux, hhB, "/plants/new", validPlantForm("Beta Basil")), http.StatusSeeOther)
	ctx := context.Background()
	inA, err := db.List(ctx, hhA)
	if err != nil {
		t.Fatal(err)
	}
	inB, err := db.List(ctx, hhB)
	if err != nil {
		t.Fatal(err)
	}
	if len(inA) != 0 || len(inB) != 1 || inB[0].Plant.Name != "Beta Basil" {
		t.Errorf("A has %d plants, B has %+v", len(inA), inB)
	}
}

func TestDraftJobsAndTheirLimitArePerHousehold(t *testing.T) {
	gate := make(chan struct{})
	t.Cleanup(func() { close(gate) })
	_, _, mux := speciesUI(t, &fakeDrafter{gate: gate, res: draftedResult(species.ConfidenceHigh)})

	var aJob string
	for i := 0; i < draftsPerHour; i++ {
		rec := doPOSTAs(t, mux, hhA, "/species/draft", askForm())
		assertStatus(t, rec, http.StatusSeeOther)
		aJob = location(t, rec)
	}
	assertStatus(t, doPOSTAs(t, mux, hhA, "/species/draft", askForm()), http.StatusTooManyRequests)

	bRec := doPOSTAs(t, mux, hhB, "/species/draft", askForm())
	assertStatus(t, bRec, http.StatusSeeOther)
	bJob := location(t, bRec)

	assertStatus(t, doGETAs(t, mux, hhA, aJob), http.StatusOK)
	assertStatus(t, doGETAs(t, mux, hhB, bJob), http.StatusOK)
	assertStatus(t, doGETAs(t, mux, hhB, aJob), http.StatusNotFound)
	assertStatus(t, doGETAs(t, mux, hhA, bJob), http.StatusNotFound)
}

func TestDraftLimitsForgetFullBuckets(t *testing.T) {
	l := newDraftLimits(2)
	l.allow(hhA, testNow)
	l.allow(hhB, testNow.Add(2*time.Hour))
	if _, kept := l.buckets[hhA]; kept {
		t.Error("a bucket that has refilled is still held")
	}
	l.allow(hhA, testNow.Add(2*time.Hour))
	if _, kept := l.buckets[hhB]; !kept {
		t.Error("a bucket that has not refilled was dropped")
	}
}

func TestTadoDeviceFlowIsPerHousehold(t *testing.T) {
	release := map[domain.HouseholdID]chan struct{}{hhA: make(chan struct{}), hhB: make(chan struct{})}
	ft := &fakeTado{
		status: climate.LinkStatus{State: climate.StateUnlinked},
		codes: []tado.DeviceCode{
			{UserCode: "AAAA-1111", VerificationURI: tadoDeviceLoginURL, ExpiresAt: testNow.Add(5 * time.Minute)},
			{UserCode: "BBBB-2222", VerificationURI: tadoDeviceLoginURL, ExpiresAt: testNow.Add(5 * time.Minute)},
		},
		waitFn: func(ctx context.Context, hh domain.HouseholdID, _ tado.DeviceCode) error {
			select {
			case <-release[hh]:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	s, mux := testSettings(t, func(s *Server) { s.Tado = ft })

	assertContains(t, doPOSTAs(t, mux, hhA, "/settings/tado", nil), "AAAA-1111")
	assertContains(t, doPOSTAs(t, mux, hhB, "/settings/tado", nil), "BBBB-2222")

	for hh, code := range map[domain.HouseholdID]string{hhA: "AAAA-1111", hhB: "BBBB-2222"} {
		deadline := time.Now().Add(2 * time.Second)
		for ft.waitedWith(hh) == "" && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if got := ft.waitedWith(hh); got != code {
			t.Fatalf("WaitForLink for %s was handed %q, want %q", hh, got, code)
		}
	}

	a := doGETAs(t, mux, hhA, "/settings/tado/status")
	assertContains(t, a, "AAAA-1111", "Waiting for authorization")
	assertNotContains(t, a, "BBBB-2222")
	b := doGETAs(t, mux, hhB, "/settings/tado/status")
	assertContains(t, b, "BBBB-2222", "Waiting for authorization")
	assertNotContains(t, b, "AAAA-1111")

	close(release[hhA])
	waitPhase(t, s, hhA, flowLinked)

	a = doGETAs(t, mux, hhA, "/settings/tado/status")
	assertContains(t, a, "Tado is linked", "home-1")
	assertNotContains(t, a, "BBBB-2222")
	b = doGETAs(t, mux, hhB, "/settings/tado/status")
	assertContains(t, b, "BBBB-2222", "Waiting for authorization")
	assertNotContains(t, b, "Tado is linked", "home-1", "AAAA-1111")
	if st := ft.Status(context.Background(), hhB); st.State != climate.StateUnlinked {
		t.Errorf("B's link = %q after A linked, want unlinked", st.State)
	}
}

func TestTestNotificationIsSentForTheRequestsHousehold(t *testing.T) {
	var sent []domain.HouseholdID
	_, mux := testSettings(t, func(s *Server) { s.Notifier = fakeNotifier{sent: &sent} })
	assertStatus(t, doPOSTAs(t, mux, hhB, "/settings/test-notification", nil), http.StatusOK)
	if !reflect.DeepEqual(sent, []domain.HouseholdID{hhB}) {
		t.Errorf("sent for %v, want [%s]", sent, hhB)
	}
}

func TestSeamsAreAskedForTheRequestsHousehold(t *testing.T) {
	var mu sync.Mutex
	envFor := map[domain.HouseholdID]int{}
	_, db, mux := testUI(t, func(_ *memDB, s *Server) {
		s.Env = func(_ context.Context, hh domain.Household, _ domain.Plant, _ domain.Species) (env care.EnvSeries) {
			mu.Lock()
			envFor[hh.ID]++
			mu.Unlock()
			return env
		}
		s.LastDigestFailed = func(_ context.Context, hh domain.HouseholdID) bool { return hh == hhB }
		s.LastNotifications = func(_ context.Context, hh domain.HouseholdID) (NotificationSnapshot, error) {
			return NotificationSnapshot{SkippedThisWeek: map[domain.HouseholdID]int{hhA: 4, hhB: 7}[hh]}, nil
		}
		s.Rooms = roomsByHousehold{
			hhA: {{RoomID: "alpha-lounge", Name: "Lounge"}},
			hhB: {{RoomID: "beta-attic", Name: "Attic"}},
		}
	})
	b := mustCreateIn(t, db, hhB, domain.Plant{
		Name: "Beta Fig", SpeciesSlug: "monstera-deliciosa", Location: domain.Indoor,
		PotDiameterCM: 18, FExposure: 1, Active: true,
	})

	assertStatus(t, doGETAs(t, mux, hhB, "/plants/"+b.ID.String()), http.StatusOK)
	assertStatus(t, doGETAs(t, mux, hhB, "/"), http.StatusOK)
	mu.Lock()
	if envFor[hhA] != 0 || envFor[hhB] == 0 {
		t.Errorf("Env calls by household = %v, want only B's", envFor)
	}
	mu.Unlock()

	assertNotContains(t, doGETAs(t, mux, hhA, "/"), "Last digest failed")
	assertContains(t, doGETAs(t, mux, hhB, "/"), "Last digest failed")

	assertContains(t, doGETAs(t, mux, hhA, "/settings/diagnostics"), "Skipped days this week: 4")
	assertContains(t, doGETAs(t, mux, hhB, "/settings/diagnostics"), "Skipped days this week: 7")

	formA := doGETAs(t, mux, hhA, "/plants/new")
	assertContains(t, formA, `value="alpha-lounge"`)
	assertNotContains(t, formA, "beta-attic")
	formB := doGETAs(t, mux, hhB, "/plants/new")
	assertContains(t, formB, `value="beta-attic"`)
	assertNotContains(t, formB, "alpha-lounge")
}

type goneEvents struct{ CareEventRepo }

func (goneEvents) Add(context.Context, domain.HouseholdID, domain.CareEvent) (domain.CareEvent, error) {
	return domain.CareEvent{}, store.ErrNotFound
}

type goneTasks struct{ CareTaskRepo }

func (goneTasks) Upsert(context.Context, domain.HouseholdID, store.CareTask) (store.CareTask, error) {
	return store.CareTask{}, store.ErrNotFound
}

// A plant can leave the household between the handler's lookup and its write.
func TestNotFoundFromAWriteIsA404(t *testing.T) {
	_, db, mux := testUI(t, func(db *memDB, s *Server) {
		s.Events = goneEvents{db}
		s.Tasks = goneTasks{newMemTasks(db)}
	})
	p := thirstyPlant(t, db)
	assertStatus(t, doPOST(t, mux, "/plants/"+p.ID.String()+"/care/water", nil), http.StatusNotFound)
	assertStatus(t, doPOST(t, mux, "/plants/"+p.ID.String()+"/tasks/water", url.Values{"enabled": {"1"}}), http.StatusNotFound)
}
