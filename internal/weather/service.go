package weather

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
)

const (
	// staleAfter matches SPEC.md §10.1's degradation ladder: a cache older
	// than this is treated as down, not just imprecise.
	staleAfter = 48 * time.Hour
	// trailingMeanDays is the width of the observed-ET0 window used to fill
	// gaps once the cache is stale.
	trailingMeanDays = 14
	// refreshPastDays is the past_days value the normal (non-backfill) fetch
	// always uses; SPEC.md §10.1 calls this out explicitly because it is what
	// lets a week-long outage self-heal without a separate recovery path.
	refreshPastDays = 7
)

// Store is the subset of *store.WeatherRepo this package depends on. Keeping
// it local (rather than taking *store.WeatherRepo directly) means tests can
// substitute an in-memory fake with no Postgres pool, while the real repo
// satisfies this interface structurally with no adapter needed.
type Store interface {
	UpsertDays(ctx context.Context, days []store.WeatherDay) error
	Range(ctx context.Context, locationKey string, from, to domain.Date) ([]store.WeatherDay, error)
	LastFetchedAt(ctx context.Context, locationKey string) (time.Time, error)
}

// Service is the storage-backed weather source the care engine reads from.
// It holds no location of its own: every call names one (SPEC §18).
type Service struct {
	Provider WeatherProvider
	Store    Store
	// Clock supplies "now" for staleness comparisons and for choosing the
	// trailing-mean window in Series. Refresh never reads the clock: rows are
	// written with FetchedAt left zero, and the store's upsert defaults
	// fetched_at to the database's own now() — one clock of record instead
	// of two that can drift.
	Clock care.Clock
	// Log is optional. Neither it nor a returned error may carry coordinates or
	// the location key made from them (SPEC §10.1).
	Log *slog.Logger
}

func NewService(provider WeatherProvider, st Store, clock care.Clock, log *slog.Logger) *Service {
	return &Service{Provider: provider, Store: st, Clock: clock, Log: log}
}

// Refresh fetches the current forecast (with SPEC.md §10.1's past_days=7)
// and upserts it into the cache. It is the scheduler's job to decide when to
// call this; this method just does the one fetch-and-store.
func (s *Service) Refresh(ctx context.Context, at domain.Coordinates) error {
	days, err := s.Provider.Daily(ctx, at, refreshPastDays)
	if err != nil {
		return fmt.Errorf("fetching weather: %w", err)
	}
	if len(days) == 0 {
		return nil
	}

	rows := toWeatherDays(at.Key(), days)
	if err := s.Store.UpsertDays(ctx, rows); err != nil {
		return fmt.Errorf("caching weather: %w", err)
	}
	if s.Log != nil {
		s.Log.Info("weather refreshed", "days", len(rows))
	}
	return nil
}

func toWeatherDays(key string, days []DailyWeather) []store.WeatherDay {
	rows := make([]store.WeatherDay, 0, len(days))
	for _, d := range days {
		rows = append(rows, store.WeatherDay{
			LocationKey: key,
			Date:        d.Date,
			Kind:        d.Kind,
			ET0MM:       d.ET0MM,
			PrecipMM:    d.PrecipMM,
			PrecipProb:  d.PrecipProb,
			TMinC:       d.TMinC,
			TMaxC:       d.TMaxC,
			FetchedAt:   d.FetchedAt,
		})
	}
	return rows
}

// Series reads the cache for [from, to] and assembles a care.EnvSeries,
// applying the degradation ladder: a cache fresher than 48h is used as-is;
// once it is older than that (or has never been fetched), any day in the
// requested range that the cache does not have is filled with the trailing
// 14-day mean of observed ET0 and zero rain, flagged Estimated. An empty or
// fully-estimated result is valid output — only a genuine store failure is
// an error. today is the household's date; the trailing mean ends the day before.
func (s *Service) Series(ctx context.Context, at domain.Coordinates, today, from, to domain.Date) (care.EnvSeries, error) {
	key := at.Key()

	cached, err := s.Store.Range(ctx, key, from, to)
	if err != nil {
		return care.EnvSeries{}, fmt.Errorf("reading cached weather: %w", err)
	}
	lastFetched, err := s.Store.LastFetchedAt(ctx, key)
	if err != nil {
		return care.EnvSeries{}, fmt.Errorf("reading weather freshness: %w", err)
	}

	now := s.now()
	stale := lastFetched.IsZero() || now.Sub(lastFetched) > staleAfter

	byDate := make(map[string]store.WeatherDay, len(cached))
	for _, row := range cached {
		byDate[row.Date.String()] = row
	}

	var meanET0 float64
	var haveMean bool
	if stale {
		meanET0, haveMean, err = s.trailingObservedMeanET0(ctx, key, today)
		if err != nil {
			return care.EnvSeries{}, err
		}
	}

	var out []care.DayEnv
	for d := from; !to.Before(d); d = d.AddDays(1) {
		row, cachedDay := byDate[d.String()]
		switch {
		case cachedDay && row.ET0MM != nil:
			out = append(out, dayEnvFromRow(d, row))
		case cachedDay:
			// The row exists but ET0 is nil (Open-Meteo returned null for
			// this day). care.DayEnv has no per-field missing flag, so a
			// fabricated 0.0 here would look like real zero-ET0 data to the
			// water-balance model. Drop the day instead of lying about it.
			continue
		case stale && haveMean:
			out = append(out, care.DayEnv{Date: d, ET0MM: meanET0, Estimated: true})
		default:
			continue
		}
	}

	return care.EnvSeries{Days: out, OutdoorStale: stale}, nil
}

func dayEnvFromRow(d domain.Date, row store.WeatherDay) care.DayEnv {
	day := care.DayEnv{
		Date:     d,
		ET0MM:    *row.ET0MM,
		Observed: row.Kind == store.WeatherObserved,
	}
	if row.PrecipMM != nil {
		day.PrecipMM = *row.PrecipMM
	}
	if row.PrecipProb != nil {
		day.PrecipProb = *row.PrecipProb
	}
	if row.TMinC != nil {
		day.TMinC = *row.TMinC
	}
	if row.TMaxC != nil {
		day.TMaxC = *row.TMaxC
	}
	return day
}

func (s *Service) trailingObservedMeanET0(ctx context.Context, key string, today domain.Date) (float64, bool, error) {
	rows, err := s.Store.Range(ctx, key, today.AddDays(-trailingMeanDays), today.AddDays(-1))
	if err != nil {
		return 0, false, fmt.Errorf("reading trailing weather: %w", err)
	}
	var sum float64
	n := 0
	for _, row := range rows {
		if row.Kind != store.WeatherObserved || row.ET0MM == nil {
			continue
		}
		sum += *row.ET0MM
		n++
	}
	if n == 0 {
		return 0, false, nil
	}
	return sum / float64(n), true, nil
}

func (s *Service) now() time.Time {
	if s.Clock == nil {
		return time.Time{}
	}
	return s.Clock.Now()
}

// RunBackfill does a one-off wider fetch (wideDays of history instead of the
// normal refreshPastDays) and upserts it, for recovering after an outage
// longer than SPEC.md §10.1's self-healing week. It takes its dependencies
// as arguments rather than a *Service so cmd can wire it as a standalone
// subcommand without constructing a full Service.
func RunBackfill(ctx context.Context, provider WeatherProvider, st Store, at domain.Coordinates, wideDays int) error {
	days, err := provider.Daily(ctx, at, wideDays)
	if err != nil {
		return fmt.Errorf("backfilling weather: %w", err)
	}
	if len(days) == 0 {
		return nil
	}

	if err := st.UpsertDays(ctx, toWeatherDays(at.Key(), days)); err != nil {
		return fmt.Errorf("caching backfilled weather: %w", err)
	}
	return nil
}
