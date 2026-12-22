package care

import (
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

// Each instant falls on another date in UTC, which is the zone the process, and
// so a timestamp fresh from the database, is in.
func TestCareCountsFromTheHouseholdsDate(t *testing.T) {
	day := domain.Date{Year: 2026, Month: time.July, Day: 10}
	const every = 5
	task := domain.SpeciesTask{Slug: "feed", Kind: domain.Fertilize, Label: "Feed", IntervalDays: every}
	species := domain.Species{Tasks: []domain.SpeciesTask{task}}

	for _, tc := range []struct {
		zone         string
		hour, minute int
	}{
		{"America/Los_Angeles", 18, 30},
		{"Pacific/Auckland", 8, 30},
		{"Europe/London", 0, 30},
	} {
		zone, err := time.LoadLocation(tc.zone)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Date(day.Year, day.Month, day.Day, tc.hour, tc.minute, 0, 0, zone)
		if domain.TodayIn(at, time.UTC) == day {
			t.Fatalf("%s: the instant has the same date in UTC, so it proves nothing", tc.zone)
		}
		for carried, instant := range map[string]time.Time{"UTC": at.UTC(), "its own zone": at} {
			added := at.AddDate(-1, 0, 0)
			feed := task.Slug
			for name, in := range map[string]struct {
				acquired *time.Time
				events   []domain.CareEvent
			}{
				"event": {&added, []domain.CareEvent{
					{Kind: domain.Water, DoneAt: instant},
					{Kind: domain.Fertilize, TaskSlug: &feed, DoneAt: instant},
				}},
				"acquired_at": {&instant, nil},
			} {
				// With no environment, water runs on its base interval.
				p := Params{Location: domain.Outdoor, MAD: 0.5, BaseIntervalDays: every, MinIntervalDays: 1, MaxIntervalDays: 30, AcquiredAt: in.acquired}
				got := ScheduleAll(p, species, in.events, EnvSeries{}, nil, zone, day)
				if len(got) != 2 {
					t.Fatalf("scheduled %d tasks, want water and feed", len(got))
				}
				for _, s := range got {
					if want := day.AddDays(every); s.Due.On != want {
						t.Errorf("%s, %s carried in %s: %s due %s, want %s", tc.zone, name, carried, s.Slug, s.Due.On, want)
					}
				}
			}
		}
	}
}
