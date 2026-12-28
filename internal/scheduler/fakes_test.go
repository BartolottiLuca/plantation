package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

var (
	hhA = domain.HouseholdID(uuid.MustParse("0a000000-0000-0000-0000-00000000000a"))
	hhB = domain.HouseholdID(uuid.MustParse("0b000000-0000-0000-0000-00000000000b"))
)

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

func (c *testClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type fakeHouseholds struct {
	mu    sync.Mutex
	list  []domain.Household
	err   error
	calls int
}

var testLocation = domain.Coordinates{Lat: 1, Lon: 2}

func household(id domain.HouseholdID, zone *time.Location, digestHour int) domain.Household {
	at := testLocation
	return domain.Household{ID: id, Name: id.String(), Settings: domain.HouseholdSettings{
		Zone: zone, DigestHour: digestHour, Coordinates: &at,
	}}
}

// households share a zone, a digest hour of 9 and a location.
func households(zone *time.Location, ids ...domain.HouseholdID) *fakeHouseholds {
	h := &fakeHouseholds{}
	for _, id := range ids {
		h.list = append(h.list, household(id, zone, 9))
	}
	return h
}

func (h *fakeHouseholds) List(context.Context) ([]domain.Household, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
	return h.list, h.err
}

// sendKey mirrors the outbox's uniqueness: a dedupe key is unique within its
// household, so two households each own their own digest:<today>.
type sendKey struct {
	hh  domain.HouseholdID
	key string
}

type fakeNotify struct {
	mu      sync.Mutex
	sent    []sendKey
	kinds   map[sendKey]string
	bodies  map[sendKey]notify.Message
	fail    error
	failKey string
}

func newFakeNotify() *fakeNotify {
	return &fakeNotify{kinds: map[sendKey]string{}, bodies: map[sendKey]notify.Message{}}
}

func (f *fakeNotify) SendOnce(_ context.Context, hh domain.HouseholdID, dedupeKey, kind string, msg notify.Message) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil && (f.failKey == "" || f.failKey == dedupeKey) {
		return f.fail
	}
	k := sendKey{hh: hh, key: dedupeKey}
	if _, ok := f.kinds[k]; ok {
		return nil
	}
	if msg.Title == "" && msg.Description == "" {
		f.kinds[k] = "skipped"
		f.sent = append(f.sent, k)
		return nil
	}
	f.kinds[k] = kind
	f.bodies[k] = msg
	f.sent = append(f.sent, k)
	return nil
}

func (f *fakeNotify) keys(hh domain.HouseholdID, prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, k := range f.sent {
		if k.hh == hh && strings.HasPrefix(k.key, prefix) {
			out = append(out, k.key)
		}
	}
	return out
}

func (f *fakeNotify) digestSent(hh domain.HouseholdID) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, k := range f.sent {
		if k.hh == hh && strings.HasPrefix(k.key, "digest:") && f.kinds[k] == "digest" {
			out = append(out, k.key)
		}
	}
	return out
}

func (f *fakeNotify) has(hh domain.HouseholdID, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.kinds[sendKey{hh: hh, key: key}]
	return ok
}

func (f *fakeNotify) kindOf(hh domain.HouseholdID, key string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.kinds[sendKey{hh: hh, key: key}]
}

func (f *fakeNotify) bodyOf(hh domain.HouseholdID, key string) notify.Message {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.bodies[sendKey{hh: hh, key: key}]
}

type fakeWeather struct {
	mu        sync.Mutex
	series    care.EnvSeries
	refreshN  int
	refreshed []domain.Coordinates
	err       error
	failAt    map[string]error
	seriesErr error
}

func (w *fakeWeather) Refresh(_ context.Context, at domain.Coordinates) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refreshN++
	w.refreshed = append(w.refreshed, at)
	if err := w.failAt[at.Key()]; err != nil {
		return err
	}
	return w.err
}

func (w *fakeWeather) Series(context.Context, domain.Coordinates, domain.Date, domain.Date, domain.Date) (care.EnvSeries, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.seriesErr != nil {
		return care.EnvSeries{}, w.seriesErr
	}
	return w.series, nil
}

type fakeAge struct {
	at  time.Time
	err error
}

func (a fakeAge) LastFetchedAt(context.Context, string) (time.Time, error) {
	return a.at, a.err
}

type fakePlants struct {
	byHH map[domain.HouseholdID][]store.PlantWithSpecies
	fail map[domain.HouseholdID]error
}

func plantsIn(hh domain.HouseholdID, rows ...store.PlantWithSpecies) *fakePlants {
	return &fakePlants{byHH: map[domain.HouseholdID][]store.PlantWithSpecies{hh: rows}}
}

func (p *fakePlants) List(_ context.Context, hh domain.HouseholdID) ([]store.PlantWithSpecies, error) {
	if err := p.fail[hh]; err != nil {
		return nil, err
	}
	return p.byHH[hh], nil
}

type fakeEvents struct {
	mu   sync.Mutex
	byHH map[domain.HouseholdID]map[uuid.UUID][]domain.CareEvent
	err  error
}

func (e *fakeEvents) LatestByKindForPlants(_ context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.err != nil {
		return nil, e.err
	}
	out := map[uuid.UUID][]domain.CareEvent{}
	for _, id := range plantIDs {
		if ev, ok := e.byHH[hh][id]; ok {
			out[id] = ev
		}
	}
	return out, nil
}

type fakeTasks struct {
	byHH map[domain.HouseholdID]map[uuid.UUID][]store.CareTask
	err  error
}

func (f *fakeTasks) ListForPlants(_ context.Context, hh domain.HouseholdID, ids []uuid.UUID) (map[uuid.UUID][]store.CareTask, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := map[uuid.UUID][]store.CareTask{}
	for _, id := range ids {
		if r, ok := f.byHH[hh][id]; ok {
			out[id] = r
		}
	}
	return out, nil
}

type fakeSampler struct {
	mu     sync.Mutex
	calls  []domain.HouseholdID
	fail   map[domain.HouseholdID]error
	status map[domain.HouseholdID]climate.LinkStatus
}

func (s *fakeSampler) Sample(_ context.Context, hh domain.HouseholdID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, hh)
	return s.fail[hh]
}

func (s *fakeSampler) Status(_ context.Context, hh domain.HouseholdID) climate.LinkStatus {
	if st, ok := s.status[hh]; ok {
		return st
	}
	return climate.LinkStatus{State: climate.StateUnlinked}
}

type fakeTokens struct {
	byHH map[domain.HouseholdID]store.TadoToken
}

func (t *fakeTokens) Load(_ context.Context, hh domain.HouseholdID) (store.TadoToken, error) {
	if tok, ok := t.byHH[hh]; ok {
		return tok, nil
	}
	return store.TadoToken{State: store.TadoUnlinked}, nil
}

func linkedTokens(ids ...domain.HouseholdID) *fakeTokens {
	t := &fakeTokens{byHH: map[domain.HouseholdID]store.TadoToken{}}
	for _, id := range ids {
		t.byHH[id] = store.TadoToken{State: store.TadoLinked}
	}
	return t
}

// fakeAuth always wants a refresh, so every linked household reaches Refresh.
type fakeAuth struct {
	mu    sync.Mutex
	calls []domain.HouseholdID
	fail  map[domain.HouseholdID]error
}

func (a *fakeAuth) NeedsRefresh(store.TadoToken, time.Time) bool { return true }

func (a *fakeAuth) Refresh(_ context.Context, hh domain.HouseholdID) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, hh)
	return a.fail[hh]
}

type roomKey struct {
	hh   domain.HouseholdID
	room uuid.UUID
}

type fakeClimate struct {
	means  map[roomKey][]store.ClimateDailyMean
	latest map[roomKey]store.ClimateSample
}

func (c *fakeClimate) DailyMeans(_ context.Context, hh domain.HouseholdID, roomID uuid.UUID, _ *time.Location, _, _ domain.Date) ([]store.ClimateDailyMean, error) {
	return c.means[roomKey{hh: hh, room: roomID}], nil
}

func (c *fakeClimate) LatestSample(_ context.Context, hh domain.HouseholdID, roomID uuid.UUID) (store.ClimateSample, error) {
	s, ok := c.latest[roomKey{hh: hh, room: roomID}]
	if !ok {
		return store.ClimateSample{}, store.ErrNotFound
	}
	return s, nil
}

type fakeSweep struct {
	n   int
	err error
}

func (s *fakeSweep) SweepStale(context.Context, time.Duration) error {
	s.n++
	return s.err
}

type fakeRetain struct {
	mu     sync.Mutex
	n      int
	before time.Time
	err    error
}

func (r *fakeRetain) PurgeOlderThan(_ context.Context, before time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.n++
	r.before = before
	return r.err
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) records(t *testing.T) []map[string]any {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		out = append(out, rec)
	}
	return out
}

// failures returns the activities logged as failed for hh.
func (b *syncBuffer) failures(t *testing.T, hh domain.HouseholdID) []string {
	t.Helper()
	var out []string
	for _, rec := range b.records(t) {
		if rec["msg"] == "scheduler activity failed" && rec["household_id"] == hh.String() {
			out = append(out, rec["activity"].(string))
		}
	}
	return out
}

func captureLog() (*slog.Logger, *syncBuffer) {
	buf := &syncBuffer{}
	return slog.New(slog.NewJSONHandler(buf, nil)), buf
}

func testSpecies() domain.Species {
	return domain.Species{
		Slug:             "test-shrub",
		CommonName:       "Test shrub",
		Kc:               0.8,
		Substrate:        domain.Peat,
		MAD:              0.5,
		BaseIntervalDays: 7,
		MinIntervalDays:  7,
		MaxIntervalDays:  14,
		MinTempC:         2,
		FrostTender:      true,
	}
}

func testPlant(id uuid.UUID, watered time.Time) store.PlantWithSpecies {
	return store.PlantWithSpecies{
		Plant: domain.Plant{
			ID:            id,
			Name:          "Alice",
			Location:      domain.Outdoor,
			PotDiameterCM: 20,
			FExposure:     1.0,
			FRain:         0.0,
			Active:        true,
			AcquiredAt:    &watered,
		},
		Species: testSpecies(),
	}
}

type fakeRooms map[domain.HouseholdID][]domain.Room

func (f fakeRooms) Get(_ context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Room, error) {
	for _, r := range f[hh] {
		if r.ID == id {
			return r, nil
		}
	}
	return domain.Room{}, store.ErrNotFound
}

func (f fakeRooms) TadoInUse(_ context.Context, hh domain.HouseholdID) ([]domain.Room, error) {
	return f[hh], nil
}
