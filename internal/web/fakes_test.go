package web

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

var (
	hhA = domain.HouseholdID(uuid.MustParse("aaaaaaaa-0000-4000-8000-00000000000a"))
	hhB = domain.HouseholdID(uuid.MustParse("bbbbbbbb-0000-4000-8000-00000000000b"))
)

const actAsHeader = "X-Test-Household"

func headerHouseholdID(r *http.Request) (domain.HouseholdID, error) {
	v := r.Header.Get(actAsHeader)
	if v == "" {
		return hhA, nil
	}
	id, err := uuid.Parse(v)
	if err != nil {
		return domain.HouseholdID{}, fmt.Errorf("parsing test household: %w", err)
	}
	return domain.HouseholdID(id), nil
}

// headerActor is the operator, as while sign-in is off, in whichever household
// the header names. It gives each the same settings; tests about settings use
// memHouseholds.
func headerActor(r *http.Request) (Actor, error) {
	id, err := headerHouseholdID(r)
	return Actor{Household: domain.Household{ID: id, Settings: testHouseholdSettings()}, Operator: true}, err
}

func testHouseholdSettings() domain.HouseholdSettings {
	return domain.HouseholdSettings{Zone: time.UTC, DigestHour: 9, Coordinates: &domain.Coordinates{Lat: 51.5, Lon: -0.12}}
}

// memHouseholds is both the settings repo and the resolver that reads it back.
type memHouseholds map[domain.HouseholdID]domain.HouseholdSettings

func (m memHouseholds) resolve(r *http.Request) (Actor, error) {
	id, err := headerHouseholdID(r)
	return Actor{Household: domain.Household{ID: id, Settings: m[id]}, Operator: true}, err
}

func (m memHouseholds) UpdateSettings(_ context.Context, hh domain.HouseholdID, s domain.HouseholdSettings) error {
	if s.Zone.String() == "Local" {
		return fmt.Errorf("saving: %w", store.ErrInvalidTimezone)
	}
	m[hh] = s
	return nil
}

type memTargets map[domain.HouseholdID]string

func (m memTargets) HasWebhook(_ context.Context, hh domain.HouseholdID) (bool, error) {
	return m[hh] != "", nil
}

func (m memTargets) SetWebhook(_ context.Context, hh domain.HouseholdID, url string) error {
	m[hh] = url
	return nil
}

func (m memTargets) ClearWebhook(_ context.Context, hh domain.HouseholdID) error {
	delete(m, hh)
	return nil
}

func as(hh domain.HouseholdID) http.Header {
	return http.Header{actAsHeader: {hh.String()}}
}

// memDB scopes like internal/store: another household's rows are ErrNotFound
// to single reads and writes, and dropped from lists.
type memDB struct {
	mu     sync.Mutex
	plants map[uuid.UUID]domain.Plant
	owner  map[uuid.UUID]domain.HouseholdID
	// species is by speciesKey, so a shared one is under its slug.
	species map[string]domain.Species
	events  []domain.CareEvent
	nextEv  int64
	clock   care.Clock
}

func newMem(clock care.Clock) *memDB {
	return &memDB{
		plants:  map[uuid.UUID]domain.Plant{},
		owner:   map[uuid.UUID]domain.HouseholdID{},
		species: map[string]domain.Species{},
		clock:   clock,
	}
}

func speciesKey(hh *domain.HouseholdID, slug string) string {
	if hh == nil {
		return slug
	}
	return hh.String() + "/" + slug
}

// speciesID is the id memDB gives the species under a key, so that a test can
// name one before it is created.
func speciesID(key string) uuid.UUID {
	return uuid.NewSHA1(uuid.Nil, []byte(key))
}

func (m *memDB) addSpecies(s domain.Species) domain.Species {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.addSpeciesLocked(s)
}

func (m *memDB) addSpeciesLocked(s domain.Species) domain.Species {
	key := speciesKey(s.HouseholdID, s.Slug)
	s.ID = speciesID(key)
	m.species[key] = s
	return s
}

func visible(hh domain.HouseholdID, s domain.Species) bool {
	return s.HouseholdID == nil || *s.HouseholdID == hh
}

func (m *memDB) speciesLocked(hh domain.HouseholdID, id uuid.UUID) (domain.Species, bool) {
	for _, s := range m.species {
		if s.ID == id && visible(hh, s) {
			return s, true
		}
	}
	return domain.Species{}, false
}

func (m *memDB) ownsLocked(hh domain.HouseholdID, plantID uuid.UUID) bool {
	o, ok := m.owner[plantID]
	return ok && o == hh
}

func (m *memDB) owns(hh domain.HouseholdID, plantID uuid.UUID) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ownsLocked(hh, plantID)
}

func (m *memDB) Create(_ context.Context, hh domain.HouseholdID, p domain.Plant) (domain.Plant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.ID == uuid.Nil {
		p.ID = uuid.New()
	}
	m.plants[p.ID] = p
	m.owner[p.ID] = hh
	return p, nil
}

func (m *memDB) Get(_ context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Plant, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, id) {
		return domain.Plant{}, store.ErrNotFound
	}
	return m.plants[id], nil
}

func (m *memDB) Update(_ context.Context, hh domain.HouseholdID, p domain.Plant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, p.ID) {
		return store.ErrNotFound
	}
	m.plants[p.ID] = p
	return nil
}

func (m *memDB) Delete(_ context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, id) {
		return store.ErrNotFound
	}
	p := m.plants[id]
	p.Active = false
	m.plants[id] = p
	return nil
}

func (m *memDB) List(_ context.Context, hh domain.HouseholdID) ([]store.PlantWithSpecies, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]store.PlantWithSpecies, 0, len(m.plants))
	for id, p := range m.plants {
		if !m.ownsLocked(hh, id) {
			continue
		}
		sp, ok := m.speciesLocked(hh, p.SpeciesID)
		if !ok {
			continue
		}
		out = append(out, store.PlantWithSpecies{Plant: p, Species: sp})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Plant.Name != out[j].Plant.Name {
			return out[i].Plant.Name < out[j].Plant.Name
		}
		return out[i].Plant.ID.String() < out[j].Plant.ID.String()
	})
	return out, nil
}

type memSpecies struct{ db *memDB }

func (m memSpecies) List(_ context.Context, hh domain.HouseholdID) ([]domain.Species, error) {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	out := make([]domain.Species, 0, len(m.db.species))
	for _, s := range m.db.species {
		if visible(hh, s) {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

func (m memSpecies) Create(_ context.Context, hh domain.HouseholdID, s domain.Species) (domain.Species, error) {
	return m.create(&hh, s)
}

func (m memSpecies) CreateShared(_ context.Context, s domain.Species) (domain.Species, error) {
	return m.create(nil, s)
}

func (m memSpecies) create(owner *domain.HouseholdID, s domain.Species) (domain.Species, error) {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	_, shared := m.db.species[s.Slug]
	_, own := m.db.species[speciesKey(owner, s.Slug)]
	if shared || own {
		return domain.Species{}, store.ErrConflict
	}
	if s.Origin == "" {
		s.Origin = domain.OriginManual
	}
	s.HouseholdID = owner
	return m.db.addSpeciesLocked(s), nil
}

func (m memSpecies) Update(_ context.Context, hh domain.HouseholdID, s domain.Species) error {
	return m.update(&hh, s)
}

func (m memSpecies) UpdateShared(_ context.Context, s domain.Species) error {
	return m.update(nil, s)
}

func (m memSpecies) update(owner *domain.HouseholdID, s domain.Species) error {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	for key, old := range m.db.species {
		if old.ID != s.ID || key != speciesKey(owner, old.Slug) {
			continue
		}
		// Mirror the real repo: an edit never rewrites identity or provenance.
		s.HouseholdID, s.Slug = old.HouseholdID, old.Slug
		s.Origin, s.AIModel, s.AIDraftedAt = old.Origin, old.AIModel, old.AIDraftedAt
		m.db.species[key] = s
		return nil
	}
	return store.ErrNotFound
}

func (m memSpecies) Get(_ context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Species, error) {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	s, ok := m.db.speciesLocked(hh, id)
	if !ok {
		return domain.Species{}, store.ErrNotFound
	}
	return s, nil
}

func (m memSpecies) FindBySlug(_ context.Context, hh domain.HouseholdID, slug string) (domain.Species, error) {
	m.db.mu.Lock()
	defer m.db.mu.Unlock()
	for _, key := range []string{speciesKey(&hh, slug), slug} {
		if s, ok := m.db.species[key]; ok {
			return s, nil
		}
	}
	return domain.Species{}, store.ErrNotFound
}

func (m *memDB) Add(_ context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, e.PlantID) {
		return domain.CareEvent{}, store.ErrNotFound
	}
	m.nextEv++
	e.ID = m.nextEv
	if e.UID == uuid.Nil {
		e.UID = uuid.New()
	}
	m.events = append(m.events, e)
	return e, nil
}

func (m *memDB) Void(_ context.Context, hh domain.HouseholdID, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.events {
		if m.events[i].ID != id {
			continue
		}
		if m.events[i].VoidedAt != nil || !m.ownsLocked(hh, m.events[i].PlantID) {
			return store.ErrNotFound
		}
		now := m.clock.Now()
		m.events[i].VoidedAt = &now
		return nil
	}
	return store.ErrNotFound
}

// LatestByKind groups by (kind, task_slug), matching the real store
// (internal/store/care_event.go): a nil slug is its own bucket per kind (the
// legacy fallback), and a real slug is its own bucket regardless of kind, so
// two tasks sharing a kind track independent last-done dates here too.
func (m *memDB) LatestByKind(_ context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, plantID) {
		return nil, nil
	}
	type key struct {
		kind domain.TaskKind
		slug string
	}
	best := map[key]domain.CareEvent{}
	for _, e := range m.events {
		if e.PlantID != plantID || e.VoidedAt != nil {
			continue
		}
		k := key{kind: e.Kind}
		if e.TaskSlug != nil {
			k.slug = *e.TaskSlug
		}
		cur, ok := best[k]
		if !ok || e.DoneAt.After(cur.DoneAt) || (e.DoneAt.Equal(cur.DoneAt) && e.ID > cur.ID) {
			best[k] = e
		}
	}
	out := make([]domain.CareEvent, 0, len(best))
	for _, e := range best {
		out = append(out, e)
	}
	return out, nil
}

func (m *memDB) History(_ context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.ownsLocked(hh, plantID) {
		return nil, nil
	}
	var out []domain.CareEvent
	for _, e := range m.events {
		if e.PlantID == plantID && e.VoidedAt == nil {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].DoneAt.Equal(out[j].DoneAt) {
			return out[i].DoneAt.After(out[j].DoneAt)
		}
		return out[i].ID > out[j].ID
	})
	return out, nil
}

func (m *memDB) AddOnce(ctx context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, bool, error) {
	if !m.owns(hh, e.PlantID) {
		return domain.CareEvent{}, false, store.ErrNotFound
	}
	for _, old := range m.eventsOf(e.PlantID) {
		if old.UID != e.UID {
			continue
		}
		if old.Kind != e.Kind || *old.TaskSlug != *e.TaskSlug {
			return domain.CareEvent{}, false, store.ErrConflict
		}
		return old, false, nil
	}
	e, err := m.Add(ctx, hh, e)
	return e, true, err
}

func (m *memDB) VoidUID(_ context.Context, hh domain.HouseholdID, plantID, uid uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, e := range m.events {
		if e.PlantID == plantID && e.UID == uid && m.ownsLocked(hh, plantID) {
			if e.VoidedAt == nil {
				now := m.clock.Now()
				m.events[i].VoidedAt = &now
			}
			return nil
		}
	}
	return store.ErrNotFound
}

func (m *memDB) LatestByKindForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error) {
	out := map[uuid.UUID][]domain.CareEvent{}
	for _, id := range plantIDs {
		ev, err := m.LatestByKind(ctx, hh, id)
		if err != nil {
			return nil, err
		}
		if len(ev) > 0 {
			out[id] = ev
		}
	}
	return out, nil
}

func (m *memDB) eventsOf(plantID uuid.UUID) []domain.CareEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.CareEvent
	for _, e := range m.events {
		if e.PlantID == plantID {
			out = append(out, e)
		}
	}
	return out
}

type roomsByHousehold map[domain.HouseholdID][]climate.RoomClimate

func (r roomsByHousehold) Rooms(_ context.Context, hh domain.HouseholdID) ([]climate.RoomClimate, error) {
	return r[hh], nil
}

// memRooms is both the rooms and what they have measured.
type memRooms struct {
	mu      sync.Mutex
	rooms   map[domain.HouseholdID][]domain.Room
	samples map[uuid.UUID][]store.ClimateSample
}

func newMemRooms() *memRooms {
	return &memRooms{rooms: map[domain.HouseholdID][]domain.Room{}, samples: map[uuid.UUID][]store.ClimateSample{}}
}

// add puts a posted room in hh, or a Tado one when it has a Tado id.
func (m *memRooms) add(hh domain.HouseholdID, name, tadoID string) domain.Room {
	r := domain.Room{Name: name, Source: domain.RoomPosted, TadoRoomID: tadoID}
	if tadoID != "" {
		r.Source = domain.RoomTado
	}
	r, _ = m.Create(context.Background(), hh, r)
	return r
}

func (m *memRooms) List(_ context.Context, hh domain.HouseholdID) ([]domain.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.rooms[hh]), nil
}

func (m *memRooms) at(hh domain.HouseholdID, id uuid.UUID) int {
	return slices.IndexFunc(m.rooms[hh], func(r domain.Room) bool { return r.ID == id })
}

func (m *memRooms) Get(_ context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.at(hh, id)
	if i < 0 {
		return domain.Room{}, store.ErrNotFound
	}
	return m.rooms[hh][i], nil
}

func (m *memRooms) Create(_ context.Context, hh domain.HouseholdID, r domain.Room) (domain.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, old := range m.rooms[hh] {
		if old.Name == r.Name || (r.TadoRoomID != "" && old.TadoRoomID == r.TadoRoomID) {
			return domain.Room{}, store.ErrConflict
		}
	}
	if len(m.rooms[hh]) == 50 {
		return domain.Room{}, store.ErrTooMany
	}
	r.ID = uuid.New()
	m.rooms[hh] = append(m.rooms[hh], r)
	return r, nil
}

func (m *memRooms) Update(_ context.Context, hh domain.HouseholdID, r domain.Room) (domain.Room, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.at(hh, r.ID)
	if i < 0 {
		return domain.Room{}, store.ErrNotFound
	}
	for _, old := range m.rooms[hh] {
		if old.Name == r.Name && old.ID != r.ID {
			return domain.Room{}, store.ErrConflict
		}
	}
	m.rooms[hh][i].Name, m.rooms[hh][i].Preset = r.Name, r.Preset
	return m.rooms[hh][i], nil
}

func (m *memRooms) Delete(_ context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.at(hh, id)
	if i < 0 {
		return store.ErrNotFound
	}
	m.rooms[hh] = slices.Delete(m.rooms[hh], i, i+1)
	delete(m.samples, id)
	return nil
}

func (m *memRooms) AddSamples(_ context.Context, hh domain.HouseholdID, samples []store.ClimateSample) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	added := 0
	for _, s := range samples {
		have := slices.ContainsFunc(m.samples[s.RoomID], func(o store.ClimateSample) bool { return o.ObservedAt.Equal(s.ObservedAt) })
		if m.at(hh, s.RoomID) < 0 || have {
			continue
		}
		m.samples[s.RoomID] = append(m.samples[s.RoomID], s)
		added++
	}
	return added, nil
}

func (m *memRooms) LatestSamples(_ context.Context, hh domain.HouseholdID) (map[uuid.UUID]store.ClimateSample, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[uuid.UUID]store.ClimateSample{}
	for _, r := range m.rooms[hh] {
		for _, s := range m.samples[r.ID] {
			if s.ObservedAt.After(out[r.ID].ObservedAt) {
				out[r.ID] = s
			}
		}
	}
	return out, nil
}

type memToken struct {
	store.HouseholdToken
	household domain.HouseholdID
	hash      string
}

type memTokens struct {
	mu   sync.Mutex
	list []memToken
}

func (m *memTokens) List(_ context.Context, hh domain.HouseholdID) ([]store.HouseholdToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []store.HouseholdToken
	for _, t := range m.list {
		if t.household == hh {
			out = append(out, t.HouseholdToken)
		}
	}
	return out, nil
}

func (m *memTokens) Create(ctx context.Context, hh domain.HouseholdID, name string, hash []byte) (store.HouseholdToken, error) {
	if have, _ := m.List(ctx, hh); len(have) == 10 {
		return store.HouseholdToken{}, store.ErrTooMany
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := memToken{HouseholdToken: store.HouseholdToken{ID: uuid.New(), Name: name, CreatedAt: testNow}, household: hh, hash: string(hash)}
	m.list = append(m.list, t)
	return t.HouseholdToken, nil
}

func (m *memTokens) Delete(_ context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, t := range m.list {
		if t.household == hh && t.ID == id {
			m.list = slices.Delete(m.list, i, i+1)
			return nil
		}
	}
	return store.ErrNotFound
}

func (m *memTokens) Household(_ context.Context, hash []byte, now time.Time) (domain.HouseholdID, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, t := range m.list {
		if t.hash == string(hash) {
			m.list[i].LastUsedAt = &now
			return t.household, nil
		}
	}
	return domain.HouseholdID{}, store.ErrNotFound
}

// captureLogs is not for a parallel test: the default logger is the process's.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &buf
}

// fakeDrafts keeps no limits of its own: a test says which one is reached.
type fakeDrafts struct {
	mu       sync.Mutex
	used     int
	spent    int64
	err      error
	started  []store.NewDraft
	finished []store.DraftEnd
}

func (f *fakeDrafts) Start(_ context.Context, _ domain.HouseholdID, d store.NewDraft) (uuid.UUID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return uuid.Nil, f.err
	}
	f.started = append(f.started, d)
	return uuid.New(), nil
}

func (f *fakeDrafts) Finish(_ context.Context, _ domain.HouseholdID, _ uuid.UUID, end store.DraftEnd) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, end)
	return nil
}

func (f *fakeDrafts) Count(context.Context, domain.HouseholdID, time.Time, time.Time) (int, error) {
	return f.used, nil
}

func (f *fakeDrafts) Spent(context.Context, time.Time) (int64, error) { return f.spent, nil }
