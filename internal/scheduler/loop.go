package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const (
	tickInterval             = 60 * time.Second
	weatherMaxAge            = time.Hour
	sampleMaxAge             = 30 * time.Minute
	indoorStaleAfter         = 3 * time.Hour
	weatherStaleAlert        = 24 * time.Hour
	sweepStaleAfter          = 10 * time.Minute
	telemetryRetentionMonths = 6
	reauthWarnAfter          = 21 * 24 * time.Hour
	activityTimeout          = 20 * time.Second
	envLookbackDays          = 90
	envHorizonDays           = 16
	heatwaveCelsius          = 32.0
)

// WeatherSource is weather.Service (Refresh + Series). Nil disables weather.
type WeatherSource interface {
	Refresh(ctx context.Context, at domain.Coordinates) error
	Series(ctx context.Context, at domain.Coordinates, today, from, to domain.Date) (care.EnvSeries, error)
}

// WeatherAge is *store.WeatherRepo.LastFetchedAt.
type WeatherAge interface {
	LastFetchedAt(ctx context.Context, locationKey string) (time.Time, error)
}

// Households is *store.HouseholdRepo.List, oldest first: the order a tick
// serves them in (SPEC §9). It can return households along with an error naming
// the ones it could not read.
type Households interface {
	List(ctx context.Context) ([]domain.Household, error)
}

// Sampler is *tado.Sampler.Sample / Status.
type Sampler interface {
	Sample(ctx context.Context, hh domain.HouseholdID) error
	Status(ctx context.Context, hh domain.HouseholdID) climate.LinkStatus
}

// TokenRepo is *store.TadoTokenRepo.Load.
type TokenRepo interface {
	Load(ctx context.Context, hh domain.HouseholdID) (store.TadoToken, error)
}

// TokenRefresher is *tado.Client (NeedsRefresh + Refresh).
type TokenRefresher interface {
	NeedsRefresh(current store.TadoToken, now time.Time) bool
	Refresh(ctx context.Context, hh domain.HouseholdID) error
}

// PlantLister is *store.PlantRepo.List.
type PlantLister interface {
	List(ctx context.Context, hh domain.HouseholdID) ([]store.PlantWithSpecies, error)
}

// EventSource is *store.CareEventRepo. The digest schedules every plant on one
// tick, so it reads the whole set in one query rather than one per plant.
type EventSource interface {
	LatestByKindForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error)
}

// TaskLister is *store.CareTaskRepo. Nil treats every catalog task as enabled.
type TaskLister interface {
	ListForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]store.CareTask, error)
}

// ClimateSource is *store.ClimateRepo.
type ClimateSource interface {
	DailyMeans(ctx context.Context, hh domain.HouseholdID, roomID uuid.UUID, zone *time.Location, from, to domain.Date) ([]store.ClimateDailyMean, error)
	LatestSample(ctx context.Context, hh domain.HouseholdID, roomID uuid.UUID) (store.ClimateSample, error)
}

// RoomSource is *store.RoomRepo.TadoInUse.
type RoomSource interface {
	Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Room, error)
	TadoInUse(ctx context.Context, hh domain.HouseholdID) ([]domain.Room, error)
}

// Notifier is notify.Notifier. Empty messages become skipped rows.
type Notifier interface {
	SendOnce(ctx context.Context, hh domain.HouseholdID, dedupeKey, kind string, msg notify.Message) error
}

// Sweeper is *notify.OutboxNotifier.SweepStale. Nil skips the sweep.
type Sweeper interface {
	SweepStale(ctx context.Context, olderThan time.Duration) error
}

// Retainer is *store.RetentionRepo. Nil skips telemetry purge.
type Retainer interface {
	PurgeOlderThan(ctx context.Context, before time.Time) error
}

// Loop is the scheduler. Construct with New; call Run from cmd.
type Loop struct {
	Clock          care.Clock
	BaseURL        string
	WeatherEnabled bool
	TadoEnabled    bool

	Lock       Locker
	Households Households
	Weather    WeatherSource
	WAge       WeatherAge
	Sampler    Sampler
	Token      TokenRepo
	Auth       TokenRefresher
	Plants     PlantLister
	Events     EventSource
	Tasks      TaskLister
	Climate    ClimateSource
	Rooms      RoomSource
	Notify     Notifier
	Sweep      Sweeper
	Retain     Retainer
	Log        *slog.Logger

	// Ticker is the wait between ticks. Tests replace it with a tiny duration
	// or ignore Run and call Tick directly.
	Ticker time.Duration

	state *loopState
}

type loopState struct {
	mu        sync.Mutex
	holding   bool
	lastTick  time.Time
	lostToken map[domain.HouseholdID]bool
}

// New copies opts and fills defaults. Clock is required.
func New(opts Loop) *Loop {
	l := opts
	l.state = &loopState{lostToken: map[domain.HouseholdID]bool{}}
	if l.Lock == nil {
		l.Lock = AlwaysLock{}
	}
	if l.Ticker <= 0 {
		l.Ticker = tickInterval
	}
	if l.Log == nil {
		l.Log = slog.Default()
	}
	return &l
}

// HoldsLock reports whether this process currently owns the scheduler lock.
func (l *Loop) HoldsLock() bool {
	if l.state == nil {
		return false
	}
	l.state.mu.Lock()
	defer l.state.mu.Unlock()
	return l.state.holding
}

// LastTick is the clock time of the most recent Tick that ran (zero if none).
func (l *Loop) LastTick() time.Time {
	if l.state == nil {
		return time.Time{}
	}
	l.state.mu.Lock()
	defer l.state.mu.Unlock()
	return l.state.lastTick
}

// Run acquires the advisory lock, sweeps once, then ticks immediately and
// every Ticker until ctx is cancelled. If the lock is not acquired it logs
// once and returns — HTTP on this replica keeps serving.
func (l *Loop) Run(ctx context.Context) {
	if l.Clock == nil {
		l.Log.Error("scheduler refused to start", "err", "clock is required")
		return
	}
	held, release, err := l.Lock.TryHold(ctx)
	if err != nil {
		l.Log.Error("scheduler lock failed", "err", err)
		return
	}
	if !held {
		l.Log.Info("scheduler lock not acquired; this replica will serve HTTP only")
		return
	}
	l.setHolding(true)
	defer func() {
		release()
		l.setHolding(false)
	}()

	l.runActivity(ctx, "sweep", l.sweep)
	l.Tick(ctx)

	ticker := time.NewTicker(l.Ticker)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.Tick(ctx)
		}
	}
}

// Tick evaluates every SPEC.md §9 condition once: the shared activities once,
// the scoped ones once per household. A failing activity is logged; the others
// still run. Each run has its own timeout.
func (l *Loop) Tick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	now := l.now()
	if l.state != nil {
		l.state.mu.Lock()
		l.state.lastTick = now
		l.state.mu.Unlock()
	}

	households, err := l.listHouseholds(ctx)
	if err != nil {
		l.Log.Error("scheduler could not read every household this tick", "served", len(households), "err", err)
	}

	refreshed := map[string]bool{}
	for _, hh := range households {
		at := hh.Settings.Coordinates
		if at == nil || refreshed[at.Key()] {
			continue
		}
		refreshed[at.Key()] = true
		// Logged under the first household at the location: the location itself is never logged.
		l.runScoped(ctx, hh, "weather", l.refreshWeather)
	}

	for _, hh := range households {
		if ctx.Err() != nil {
			return
		}
		l.runScoped(ctx, hh, "tado_sample", l.sampleTado)
		l.runScoped(ctx, hh, "tado_token", l.refreshToken)
		l.runScoped(ctx, hh, "digest", l.digestAndAlerts)
	}

	if now.In(time.UTC).Minute() == 0 {
		l.runActivity(ctx, "sweep", l.sweep)
	}
	l.runActivity(ctx, "purge", l.purgeTelemetry)
}

func (l *Loop) listHouseholds(ctx context.Context) ([]domain.Household, error) {
	if l.Households == nil {
		return nil, errors.New("no household source configured")
	}
	lctx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()
	out, err := l.Households.List(lctx)
	if err != nil {
		return out, fmt.Errorf("listing households: %w", err)
	}
	return out, nil
}

func (l *Loop) runActivity(ctx context.Context, name string, fn func(context.Context) error) {
	actx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()
	if err := fn(actx); err != nil {
		l.Log.Error("scheduler activity failed", "activity", name, "err", err)
	}
}

func (l *Loop) runScoped(ctx context.Context, hh domain.Household, name string, fn func(context.Context, domain.Household) error) {
	actx, cancel := context.WithTimeout(ctx, activityTimeout)
	defer cancel()
	if err := fn(actx, hh); err != nil {
		l.Log.Error("scheduler activity failed", "activity", name, "household_id", hh.ID.String(), "err", err)
	}
}

func (l *Loop) now() time.Time {
	if l.Clock == nil {
		return time.Time{}
	}
	return l.Clock.Now()
}

func (l *Loop) today(hh domain.Household) domain.Date {
	return domain.TodayIn(l.now(), hh.Settings.Zone)
}

func pastDigestHour(hh domain.Household, now time.Time) bool {
	return now.In(hh.Settings.Zone).Hour() >= hh.Settings.DigestHour
}

func (l *Loop) setHolding(v bool) {
	if l.state == nil {
		return
	}
	l.state.mu.Lock()
	l.state.holding = v
	l.state.mu.Unlock()
}
