package web

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const upcomingHorizonDays = 7

// scheduled is one task a plant owes, carried alongside the plant and species
// it belongs to so a template can render both without a second lookup. Slug
// and Label come straight from care.ScheduledTask — the engine is the single
// source of what a task is called, so this package never re-derives a label
// from Due.Kind alone (two tasks can share a kind).
type scheduled struct {
	Plant   domain.Plant
	Species domain.Species
	Slug    string
	Label   string
	Due     care.Due
	Expl    care.Explanation
}

type taskView struct {
	PlantID     uuid.UUID
	PlantName   string
	Slug        string
	Kind        domain.TaskKind
	Label       string
	Summary     string
	DueOn       string
	Status      care.Status
	StatusLabel string
	Preselected bool
}

type explPanel struct {
	Kind            string
	KindLabel       string
	Mode            string
	CapacityMM      string
	DeficitMM       string
	ThresholdMM     string
	DepletionPct    string
	MeanETcMMPerDay string
	EffectiveRainMM string
	Deferred        bool
	DeferredReason  string
	ClampedBy       string
	OutdoorStale    bool
	IndoorDataStale bool
	Summary         string
	EmptyEnv        bool
}

type eventView struct {
	ID     int64
	Kind   string
	DoneOn string
	Source string
	Note   string
}

func (s *Server) activeRows(ctx context.Context, hh domain.Household) ([]store.PlantWithSpecies, error) {
	rows, err := s.Plants.List(ctx, hh.ID)
	if err != nil {
		return nil, fmt.Errorf("listing plants: %w", err)
	}
	out := make([]store.PlantWithSpecies, 0, len(rows))
	for _, row := range rows {
		if row.Plant.Active {
			out = append(out, row)
		}
	}
	return out, nil
}

func toScheduled(p domain.Plant, sp domain.Species, tasks []care.ScheduledTask) []scheduled {
	out := make([]scheduled, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, scheduled{
			Plant: p, Species: sp, Slug: t.Slug, Label: t.Label, Due: t.Due, Expl: t.Expl,
		})
	}
	return out
}

func (s *Server) schedulePlant(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species) ([]scheduled, error) {
	if sp.Slug == "" {
		return nil, nil
	}
	events, err := s.Events.LatestByKind(ctx, hh.ID, p.ID)
	if err != nil {
		return nil, fmt.Errorf("latest care events: %w", err)
	}
	today := s.today(hh)
	env := s.envFor(ctx, hh, p, sp)
	params := care.Effective(p, sp)

	controls, err := s.taskControls(ctx, hh, p.ID)
	if err != nil {
		return nil, err
	}

	return toScheduled(p, sp, care.ScheduleAll(params, sp, events, env, controls, hh.Settings.Zone, today)), nil
}

// taskControls reads the per-plant overrides the digest also applies. Both
// sides go through care.ScheduleAll so the dashboard and the digest cannot
// disagree about what is due (SPEC §6).
func (s *Server) taskControls(ctx context.Context, hh domain.Household, plantID uuid.UUID) ([]care.TaskControl, error) {
	if s.Tasks == nil {
		return nil, nil
	}
	rows, err := s.Tasks.List(ctx, hh.ID, plantID)
	if err != nil {
		return nil, fmt.Errorf("listing care tasks: %w", err)
	}
	return toControls(rows), nil
}

func toControls(rows []store.CareTask) []care.TaskControl {
	out := make([]care.TaskControl, 0, len(rows))
	for _, t := range rows {
		out = append(out, care.TaskControl{
			Slug:                 t.TaskSlug,
			Enabled:              t.Enabled,
			IntervalDaysOverride: t.IntervalDaysOverride,
			SnoozedUntil:         t.SnoozedUntil,
		})
	}
	return out
}

// scheduleRows schedules a whole list with two queries rather than two per
// plant: the dashboard renders every plant at once, so per-plant reads here are
// one round trip each.
func (s *Server) scheduleRows(ctx context.Context, hh domain.Household, rows []store.PlantWithSpecies) ([]scheduled, error) {
	ids := make([]uuid.UUID, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.Plant.ID)
	}
	events, err := s.Events.LatestByKindForPlants(ctx, hh.ID, ids)
	if err != nil {
		return nil, fmt.Errorf("latest care events: %w", err)
	}
	controls, err := s.taskControlsForPlants(ctx, hh, ids)
	if err != nil {
		return nil, err
	}

	today := s.today(hh)
	var out []scheduled
	for _, row := range rows {
		if row.Species.Slug == "" {
			continue
		}
		params := care.Effective(row.Plant, row.Species)
		env := s.envFor(ctx, hh, row.Plant, row.Species)
		tasks := care.ScheduleAll(params, row.Species, events[row.Plant.ID], env, controls[row.Plant.ID], hh.Settings.Zone, today)
		out = append(out, toScheduled(row.Plant, row.Species, tasks)...)
	}
	return out, nil
}

func (s *Server) taskControlsForPlants(ctx context.Context, hh domain.Household, ids []uuid.UUID) (map[uuid.UUID][]care.TaskControl, error) {
	out := map[uuid.UUID][]care.TaskControl{}
	if s.Tasks == nil || len(ids) == 0 {
		return out, nil
	}
	rows, err := s.Tasks.ListForPlants(ctx, hh.ID, ids)
	if err != nil {
		return nil, fmt.Errorf("listing care tasks: %w", err)
	}
	for id, tasks := range rows {
		out[id] = toControls(tasks)
	}
	return out, nil
}

// dueWithin is what is overdue, due today or due in the next days, soonest first.
func dueWithin(today domain.Date, days int, tasks []scheduled) []scheduled {
	horizon := today.AddDays(days)
	var out []scheduled
	for _, t := range tasks {
		switch t.Due.Status {
		case care.StatusOverdue, care.StatusDueToday:
			out = append(out, t)
		case care.StatusUpcoming:
			if !horizon.Before(t.Due.On) {
				out = append(out, t)
			}
		}
	}
	slices.SortFunc(out, func(a, b scheduled) int {
		return cmp.Or(
			cmp.Compare(a.Due.On.String(), b.Due.On.String()),
			cmp.Compare(a.Plant.Name, b.Plant.Name),
			cmp.Compare(a.Slug, b.Slug),
		)
	})
	return out
}

func groupDashboard(today domain.Date, tasks []scheduled) (overdue, dueToday, upcoming []taskView) {
	for _, t := range dueWithin(today, upcomingHorizonDays, tasks) {
		switch v := taskOf(t); t.Due.Status {
		case care.StatusOverdue:
			overdue = append(overdue, v)
		case care.StatusDueToday:
			dueToday = append(dueToday, v)
		default:
			upcoming = append(upcoming, v)
		}
	}
	return overdue, dueToday, upcoming
}

func taskOf(t scheduled) taskView {
	return taskView{
		PlantID:     t.Plant.ID,
		PlantName:   t.Plant.Name,
		Slug:        t.Slug,
		Kind:        t.Due.Kind,
		Label:       t.Label,
		Summary:     t.Expl.Summary,
		DueOn:       t.Due.On.String(),
		Status:      t.Due.Status,
		StatusLabel: statusLabel(t.Due.Status),
	}
}

// kindLabel is the fallback display name for a kind with no specific task
// label available — a legacy care-history event, or an event whose task has
// since been removed from the catalog. Anywhere a real domain.SpeciesTask (or
// the water pseudo-task) is in hand, its Label is used instead of this.
func kindLabel(k domain.TaskKind) string {
	switch k {
	case domain.Water:
		return "Water"
	case domain.Prune:
		return "Prune"
	case domain.Pinch:
		return "Pinch"
	case domain.Deadhead:
		return "Deadhead"
	case domain.Fertilize:
		return "Fertilize"
	case domain.TopDress:
		return "Top-dress"
	case domain.Repot:
		return "Repot"
	case domain.Divide:
		return "Divide"
	case domain.Harvest:
		return "Harvest"
	case domain.Mulch:
		return "Mulch"
	case domain.Stake:
		return "Stake"
	case domain.Inspect:
		return "Inspect"
	default:
		return string(k)
	}
}

func statusLabel(st care.Status) string {
	switch st {
	case care.StatusOverdue:
		return "Overdue"
	case care.StatusDueToday:
		return "Due today"
	case care.StatusUpcoming:
		return "Upcoming"
	default:
		return string(st)
	}
}

func waterPanel(tasks []scheduled) explPanel {
	for _, t := range tasks {
		if t.Due.Kind == domain.Water {
			return panelOf(t)
		}
	}
	return explPanel{}
}

func panelOf(t scheduled) explPanel {
	e := t.Expl
	clamped := e.ClampedBy
	if clamped == "" {
		clamped = "none"
	}
	return explPanel{
		Kind:            string(t.Due.Kind),
		KindLabel:       t.Label,
		Mode:            e.Mode,
		CapacityMM:      fmt.Sprintf("%.1f", e.CapacityMM),
		DeficitMM:       fmt.Sprintf("%.1f", e.DeficitMM),
		ThresholdMM:     fmt.Sprintf("%.1f", e.ThresholdMM),
		DepletionPct:    fmt.Sprintf("%.0f%%", e.DepletionPct*100),
		MeanETcMMPerDay: fmt.Sprintf("%.2f", e.MeanETcMMPerDay),
		EffectiveRainMM: fmt.Sprintf("%.1f", e.EffectiveRainMM),
		Deferred:        e.Deferred,
		DeferredReason:  e.DeferredReason,
		ClampedBy:       clamped,
		OutdoorStale:    e.OutdoorStale,
		IndoorDataStale: e.IndoorDataStale,
		Summary:         e.Summary,
		EmptyEnv:        e.Mode == care.ModeBaseInterval,
	}
}

// taskLabel resolves the best available name for a logged event: the species
// task it names by slug, if that task still exists in the catalog, else the
// generic kind label — which is also what a legacy (nil-slug) event gets,
// since there is nothing more specific to show for one.
func taskLabel(sp domain.Species, e domain.CareEvent) string {
	if e.TaskSlug != nil {
		for _, t := range sp.Tasks {
			if t.Slug == *e.TaskSlug {
				return t.Label
			}
		}
	}
	return kindLabel(e.Kind)
}

func (s *Server) history(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species) ([]eventView, error) {
	all, err := s.Events.History(ctx, hh.ID, p.ID)
	if err != nil {
		return nil, fmt.Errorf("listing care events: %w", err)
	}
	out := make([]eventView, 0, len(all))
	for _, e := range all {
		out = append(out, eventView{
			ID:     e.ID,
			Kind:   taskLabel(sp, e),
			DoneOn: domain.TodayIn(e.DoneAt, hh.Settings.Zone).String(),
			Source: e.Source,
			Note:   e.Note,
		})
	}
	return out, nil
}

func worstStatus(tasks []scheduled) (care.Status, string) {
	var best care.Status
	summary := ""
	rank := func(st care.Status) int {
		switch st {
		case care.StatusOverdue:
			return 3
		case care.StatusDueToday:
			return 2
		case care.StatusUpcoming:
			return 1
		default:
			return 0
		}
	}
	for _, t := range tasks {
		if rank(t.Due.Status) > rank(best) {
			best = t.Due.Status
			summary = t.Expl.Summary
		}
	}
	return best, summary
}

// control is one task this plant can have, and the household's say over it.
type control struct {
	Slug, Label  string
	Enabled      bool
	IntervalDays *int // the household's own
	CatalogDays  int  // 0 for water, whose interval is physics-derived
	SnoozedUntil *domain.Date
	Suppressed   bool // not running today, for whatever reason
}

// plantControls lists every task this plant can have, joined with whatever
// control rows exist. It walks sp.Tasks directly — the same list
// care.ScheduleAll walks — so nothing can offer a task the engine would not
// schedule, and two tasks sharing a kind are two rows rather than one.
func (s *Server) plantControls(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species) ([]control, error) {
	if sp.Slug == "" {
		return nil, nil
	}
	rows, err := s.taskControls(ctx, hh, p.ID)
	if err != nil {
		return nil, err
	}
	out := []control{{Slug: domain.WaterSlug, Label: "Water"}}
	for _, t := range sp.Tasks {
		if care.TaskApplies(t, p.Location, p.InGround) {
			out = append(out, control{Slug: t.Slug, Label: t.Label, CatalogDays: t.IntervalDays})
		}
	}
	today := s.today(hh)
	for i := range out {
		c := &out[i]
		c.Enabled, c.Suppressed = true, !care.TaskActive(rows, c.Slug, today)
		for _, row := range rows {
			if row.Slug == c.Slug {
				c.Enabled, c.IntervalDays, c.SnoozedUntil = row.Enabled, row.IntervalDaysOverride, row.SnoozedUntil
			}
		}
	}
	return out, nil
}

// controlView is one row of the per-plant task settings form.
type controlView struct {
	PlantID      string
	Slug         string
	Label        string
	Enabled      bool
	IntervalDays string // "" when the catalog interval is in force
	CatalogDays  int
	SnoozedUntil string // "" when not snoozed, else YYYY-MM-DD
	Suppressed   bool
}

func (s *Server) taskControlViews(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species) ([]controlView, error) {
	controls, err := s.plantControls(ctx, hh, p, sp)
	if err != nil {
		return nil, err
	}
	out := make([]controlView, 0, len(controls))
	for _, c := range controls {
		v := controlView{
			PlantID: p.ID.String(), Slug: c.Slug, Label: c.Label,
			Enabled: c.Enabled, CatalogDays: c.CatalogDays, Suppressed: c.Suppressed,
		}
		if c.IntervalDays != nil {
			v.IntervalDays = strconv.Itoa(*c.IntervalDays)
		}
		if c.SnoozedUntil != nil {
			v.SnoozedUntil = c.SnoozedUntil.String()
		}
		out = append(out, v)
	}
	return out, nil
}

// findTask resolves a slug from a route into the TaskKind that goes on a
// domain.CareEvent / store.CareTask, and reports whether it names a real
// task: the reserved water slug, or one of sp.Tasks. This is the single place
// a slug from a URL is validated against what a species actually offers,
// mirroring how parseKind validated a fixed kind set before task identity
// existed.
func findTask(sp domain.Species, slug string) (kind domain.TaskKind, label string, ok bool) {
	if slug == domain.WaterSlug {
		return domain.Water, "Water", true
	}
	for _, t := range sp.Tasks {
		if t.Slug == slug {
			return t.Kind, t.Label, true
		}
	}
	return "", "", false
}
