package scheduler

import (
	"context"
	"errors"
	"fmt"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
)

// PlantEnv builds the care.EnvSeries for one of hh's plants, reading hh's room
// climate. web.Server.Env can point here.
func (l *Loop) PlantEnv(ctx context.Context, hh domain.Household, p domain.Plant, _ domain.Species) care.EnvSeries {
	today := l.today(hh)
	from, to := envRange(today)

	var env care.EnvSeries
	if l.WeatherEnabled {
		got, err := l.outdoorSeries(ctx, hh, today)
		if err != nil {
			l.Log.Error("reading weather series", "household_id", hh.ID.String(), "err", err)
		} else {
			env = got
		}
	}

	if p.Location != domain.Indoor || p.RoomID == nil || l.Climate == nil {
		if p.Location == domain.Indoor {
			env.IndoorDataStale = true
		}
		return env
	}

	room, err := l.Rooms.Get(ctx, hh.ID, *p.RoomID)
	if err != nil {
		l.Log.Error("reading the room of a plant", "household_id", hh.ID.String(), "err", err)
		env.IndoorDataStale = true
		return env
	}
	if room.Preset != nil {
		env.IndoorPreset = room.Preset
		return env
	}

	means, err := l.Climate.DailyMeans(ctx, hh.ID, *p.RoomID, hh.Settings.Zone, from, to)
	if err != nil {
		l.Log.Error("reading indoor daily means", "household_id", hh.ID.String(), "err", err)
		env.IndoorDataStale = true
		return env
	}
	env.Indoor = make([]care.IndoorDay, 0, len(means))
	for _, m := range means {
		env.Indoor = append(env.Indoor, care.IndoorDay{
			Date:        m.Date,
			TempC:       m.TempC,
			HumidityPct: m.HumidityPct,
		})
	}

	latest, err := l.Climate.LatestSample(ctx, hh.ID, *p.RoomID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			l.Log.Error("reading latest indoor sample", "household_id", hh.ID.String(), "err", err)
		}
		env.IndoorDataStale = true
		return env
	}
	if l.now().Sub(latest.ObservedAt) > indoorStaleAfter {
		env.IndoorDataStale = true
	}
	return env
}

func envRange(today domain.Date) (from, to domain.Date) {
	return today.AddDays(-envLookbackDays), today.AddDays(envHorizonDays)
}

func (l *Loop) outdoorSeries(ctx context.Context, hh domain.Household, today domain.Date) (care.EnvSeries, error) {
	at := hh.Settings.Coordinates
	if l.Weather == nil || at == nil {
		return care.EnvSeries{}, nil
	}
	from, to := envRange(today)
	got, err := l.Weather.Series(ctx, *at, today, from, to)
	if err != nil {
		return care.EnvSeries{}, fmt.Errorf("weather series: %w", err)
	}
	return got, nil
}
