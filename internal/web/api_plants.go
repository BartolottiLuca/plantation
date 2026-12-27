package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

type apiList[T any] struct {
	Items []T `json:"items"`
}

type apiTask struct {
	PlantID   uuid.UUID       `json:"plant_id"`
	PlantName string          `json:"plant_name"`
	Slug      string          `json:"slug" doc:"Which of the plant's tasks this is. water is the same for every plant."`
	Kind      domain.TaskKind `json:"kind"`
	Label     string          `json:"label"`
	DueOn     domain.Date     `json:"due_on"`
	Status    care.Status     `json:"status"`
	Summary   string          `json:"summary" doc:"Why it is due then, in a sentence."`
}

func apiTasks(tasks []scheduled) []apiTask {
	out := make([]apiTask, len(tasks))
	for i, t := range tasks {
		out[i] = apiTask{
			PlantID: t.Plant.ID, PlantName: t.Plant.Name, Slug: t.Slug, Kind: t.Due.Kind, Label: t.Label,
			DueOn: t.Due.On, Status: t.Due.Status, Summary: t.Expl.Summary,
		}
	}
	return out
}

type apiSchedule struct {
	Today domain.Date `json:"today" doc:"The day it is for the household."`
	Items []apiTask   `json:"items" doc:"Soonest first, so what is overdue leads."`
}

func (s *Server) apiSchedule(c *apiCall, _ nothing) (apiSchedule, error) {
	days, err := c.query("days")
	if err != nil {
		return apiSchedule{}, err
	}
	rows, err := s.activeRows(c.Context(), c.Household)
	if err != nil {
		return apiSchedule{}, err
	}
	tasks, err := s.scheduleRows(c.Context(), c.Household, rows)
	if err != nil {
		return apiSchedule{}, err
	}
	today := s.today(c.Household)
	return apiSchedule{Today: today, Items: apiTasks(dueWithin(today, days, tasks))}, nil
}

type apiPlant struct {
	ID uuid.UUID `json:"id"`
	plantInput
	SpeciesName string `json:"species_name"`
}

func apiPlantFrom(p domain.Plant, sp domain.Species) apiPlant {
	return apiPlant{ID: p.ID, plantInput: inputFromPlant(p), SpeciesName: sp.CommonName}
}

type apiPlantSummary struct {
	apiPlant
	Status  *care.Status `json:"status" doc:"The most pressing of its tasks'. Null when it has none."`
	Summary string       `json:"summary" doc:"About that task."`
}

func (s *Server) apiPlants(c *apiCall, _ nothing) (apiList[apiPlantSummary], error) {
	var out apiList[apiPlantSummary]
	rows, err := s.activeRows(c.Context(), c.Household)
	if err != nil {
		return out, err
	}
	tasks, err := s.scheduleRows(c.Context(), c.Household, rows)
	if err != nil {
		return out, err
	}
	byPlant := map[uuid.UUID][]scheduled{}
	for _, t := range tasks {
		byPlant[t.Plant.ID] = append(byPlant[t.Plant.ID], t)
	}
	for _, row := range rows {
		p := apiPlantSummary{apiPlant: apiPlantFrom(row.Plant, row.Species)}
		if st, summary := worstStatus(byPlant[row.Plant.ID]); st != "" {
			p.Status, p.Summary = &st, summary
		}
		out.Items = append(out.Items, p)
	}
	return out, nil
}

type apiControl struct {
	Slug                string       `json:"slug"`
	Label               string       `json:"label"`
	Enabled             bool         `json:"enabled"`
	IntervalDays        *int         `json:"interval_days" doc:"The household's own. Null when it has set none."`
	SpeciesIntervalDays *int         `json:"species_interval_days" doc:"Null for water, which the water balance times."`
	SnoozeUntil         *domain.Date `json:"snooze_until"`
	Active              bool         `json:"active" doc:"False while it is off or snoozed."`
}

func apiControlFrom(ctl control) apiControl {
	out := apiControl{
		Slug: ctl.Slug, Label: ctl.Label, Enabled: ctl.Enabled, IntervalDays: ctl.IntervalDays,
		SnoozeUntil: ctl.SnoozedUntil, Active: !ctl.Suppressed,
	}
	if ctl.CatalogDays != 0 {
		out.SpeciesIntervalDays = &ctl.CatalogDays
	}
	return out
}

// apiWaterBalance is how the next watering was worked out (SPEC §7).
type apiWaterBalance struct {
	Mode            string  `json:"mode" doc:"Which data it was worked out from."`
	CapacityMM      float64 `json:"capacity_mm" doc:"What the soil holds."`
	DeficitMM       float64 `json:"deficit_mm" doc:"What has gone from it."`
	ThresholdMM     float64 `json:"threshold_mm" doc:"The deficit at which it needs water."`
	Depletion       float64 `json:"depletion" doc:"The deficit as a share of the capacity: 0 full, 1 empty."`
	MeanETcMMPerDay float64 `json:"mean_etc_mm_per_day" doc:"What the plant has been using."`
	EffectiveRainMM float64 `json:"effective_rain_mm"`
	Deferred        bool    `json:"deferred" doc:"Put off, because rain is coming."`
	DeferredReason  *string `json:"deferred_reason"`
	ClampedBy       *string `json:"clamped_by" doc:"The limit that moved the date, if one did."`
	OutdoorStale    bool    `json:"outdoor_stale" doc:"The weather it used is old."`
	IndoorStale     bool    `json:"indoor_stale" doc:"The room readings it used are old."`
}

func apiWaterFrom(tasks []scheduled) *apiWaterBalance {
	for _, t := range tasks {
		if t.Due.Kind != domain.Water {
			continue
		}
		e := t.Expl
		return &apiWaterBalance{
			Mode: e.Mode, CapacityMM: e.CapacityMM, DeficitMM: e.DeficitMM, ThresholdMM: e.ThresholdMM,
			Depletion: e.DepletionPct, MeanETcMMPerDay: e.MeanETcMMPerDay, EffectiveRainMM: e.EffectiveRainMM,
			Deferred: e.Deferred, DeferredReason: orNull(e.DeferredReason), ClampedBy: orNull(e.ClampedBy),
			OutdoorStale: e.OutdoorStale, IndoorStale: e.IndoorDataStale,
		}
	}
	return nil
}

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type apiPlantDetail struct {
	apiPlant
	Tasks        []apiTask        `json:"tasks" doc:"What it is due, however far off."`
	Controls     []apiControl     `json:"controls" doc:"Every task it can have, those that are off among them."`
	WaterBalance *apiWaterBalance `json:"water_balance" doc:"Null while watering is off or snoozed."`
}

func (s *Server) apiPlantDetail(ctx context.Context, hh domain.Household, p domain.Plant) (apiPlantDetail, error) {
	sp, _, err := s.loadSpecies(ctx, hh, p.SpeciesID)
	if err != nil {
		return apiPlantDetail{}, fmt.Errorf("loading species: %w", err)
	}
	tasks, err := s.schedulePlant(ctx, hh, p, sp)
	if err != nil {
		return apiPlantDetail{}, err
	}
	controls, err := s.plantControls(ctx, hh, p, sp)
	if err != nil {
		return apiPlantDetail{}, err
	}
	out := apiPlantDetail{apiPlant: apiPlantFrom(p, sp), Tasks: apiTasks(tasks), WaterBalance: apiWaterFrom(tasks)}
	for _, ctl := range controls {
		out.Controls = append(out.Controls, apiControlFrom(ctl))
	}
	return out, nil
}

func (s *Server) pathPlant(c *apiCall) (domain.Plant, error) {
	id, err := c.uuid("id")
	if err != nil {
		return domain.Plant{}, err
	}
	p, err := s.Plants.Get(c.Context(), c.Household.ID, id)
	if err == nil && !p.Active {
		err = store.ErrNotFound
	}
	return p, err
}

func (s *Server) apiPlant(c *apiCall, _ nothing) (apiPlantDetail, error) {
	p, err := s.pathPlant(c)
	if err != nil {
		return apiPlantDetail{}, err
	}
	return s.apiPlantDetail(c.Context(), c.Household, p)
}

type newPlant struct {
	plantInput
	LastWatered *domain.Date `json:"last_watered" doc:"Within the last year. Watering is counted from it, or from today when it is null."`
}

func (s *Server) apiAddPlant(c *apiCall, in newPlant) (apiPlantDetail, error) {
	now := s.Clock.Now()
	p := domain.Plant{Active: true, AcquiredAt: &now}
	errs, err := s.checkPlant(c.Context(), c.Household, in.plantInput, &p)
	if err != nil {
		return apiPlantDetail{}, err
	}
	watered := wateredOn(in.LastWatered, now, c.Household.Settings.Zone, errs)
	if err := errs.refusal(); err != nil {
		return apiPlantDetail{}, err
	}
	created, err := s.createPlant(c.Context(), c.Household, p, watered, "api")
	if err != nil {
		return apiPlantDetail{}, err
	}
	return s.apiPlantDetail(c.Context(), c.Household, created)
}

func (s *Server) apiChangePlant(c *apiCall, in plantInput) (apiPlantDetail, error) {
	p, err := s.pathPlant(c)
	if err != nil {
		return apiPlantDetail{}, err
	}
	errs, err := s.checkPlant(c.Context(), c.Household, in, &p)
	if err != nil {
		return apiPlantDetail{}, err
	}
	if err := errs.refusal(); err != nil {
		return apiPlantDetail{}, err
	}
	if err := s.Plants.Update(c.Context(), c.Household.ID, p); err != nil {
		return apiPlantDetail{}, fmt.Errorf("updating plant: %w", err)
	}
	return s.apiPlantDetail(c.Context(), c.Household, p)
}

func (s *Server) apiDeletePlant(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Plants.Delete(c.Context(), c.Household.ID, id)
}

type apiCareEvent struct {
	ID       uuid.UUID       `json:"id"`
	Task     *string         `json:"task" doc:"The slug of the task it was. Null for one logged before tasks had slugs."`
	Kind     domain.TaskKind `json:"kind"`
	Label    string          `json:"label"`
	DoneAt   time.Time       `json:"done_at"`
	Note     string          `json:"note"`
	Source   string          `json:"source" doc:"Where it was logged: web or api."`
	UndoneAt *time.Time      `json:"undone_at" doc:"When it was undone. Undone events are not listed."`
}

func apiEventFrom(sp domain.Species, e domain.CareEvent) apiCareEvent {
	return apiCareEvent{
		ID: e.UID, Task: e.TaskSlug, Kind: e.Kind, Label: taskLabel(sp, e),
		DoneAt: e.DoneAt, Note: e.Note, Source: e.Source, UndoneAt: e.VoidedAt,
	}
}

func (s *Server) apiCareEvents(c *apiCall, _ nothing) (apiList[apiCareEvent], error) {
	var out apiList[apiCareEvent]
	p, err := s.pathPlant(c)
	if err != nil {
		return out, err
	}
	sp, _, err := s.loadSpecies(c.Context(), c.Household, p.SpeciesID)
	if err != nil {
		return out, fmt.Errorf("loading species: %w", err)
	}
	events, err := s.Events.History(c.Context(), c.Household.ID, p.ID)
	if err != nil {
		return out, fmt.Errorf("listing care events: %w", err)
	}
	for _, e := range events {
		out.Items = append(out.Items, apiEventFrom(sp, e))
	}
	return out, nil
}

type newCareEvent struct {
	ID     uuid.UUID  `json:"id" doc:"Chosen by the client before its first attempt. Sent again, the event is not logged again."`
	Task   string     `json:"task" doc:"The slug of one of the plant's tasks."`
	DoneAt *time.Time `json:"done_at" doc:"Now, when it is null. At most 365 days ago and 5 minutes ahead."`
}

const (
	careEventMaxAge = 365 * 24 * time.Hour
	// clockSkew is how fast a client's clock may be.
	clockSkew = 5 * time.Minute
)

func (s *Server) apiLogCare(c *apiCall, in newCareEvent) (apiCareEvent, error) {
	p, err := s.pathPlant(c)
	if err != nil {
		return apiCareEvent{}, err
	}
	sp, _, err := s.loadSpecies(c.Context(), c.Household, p.SpeciesID)
	if err != nil {
		return apiCareEvent{}, fmt.Errorf("loading species: %w", err)
	}
	errs := fieldErrors{}
	if in.ID == uuid.Nil {
		errs.set("id", "Choose a random UUID")
	}
	kind, _, ok := findTask(sp, in.Task)
	if !ok {
		errs.set("task", "The plant has no such task")
	}
	now := s.Clock.Now()
	at := now
	if in.DoneAt != nil {
		switch at = *in.DoneAt; {
		case at.After(now.Add(clockSkew)):
			errs.set("done_at", "Cannot be in the future")
		case at.Before(now.Add(-careEventMaxAge)):
			errs.set("done_at", "Must be within the last year")
		case at.After(now):
			at = now
		}
	}
	if err := errs.refusal(); err != nil {
		return apiCareEvent{}, err
	}
	e, created, err := s.Events.AddOnce(c.Context(), c.Household.ID, domain.CareEvent{
		UID: in.ID, PlantID: p.ID, Kind: kind, TaskSlug: &in.Task, DoneAt: at, Source: "api",
	})
	if errors.Is(err, store.ErrConflict) {
		return apiCareEvent{}, &refusal{Code: codeConflict, Message: "That id is another task's event."}
	}
	if err != nil {
		return apiCareEvent{}, err
	}
	if !created {
		c.status = http.StatusOK
	}
	return apiEventFrom(sp, e), nil
}

func (s *Server) apiUndoCare(c *apiCall, _ nothing) (nothing, error) {
	plant, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	event, err := c.uuid("event")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Events.VoidUID(c.Context(), c.Household.ID, plant, event)
}

func (s *Server) apiChangeTask(c *apiCall, in taskInput) (apiControl, error) {
	p, err := s.pathPlant(c)
	if err != nil {
		return apiControl{}, err
	}
	sp, _, err := s.loadSpecies(c.Context(), c.Household, p.SpeciesID)
	if err != nil {
		return apiControl{}, fmt.Errorf("loading species: %w", err)
	}
	slug := c.PathValue("slug")
	kind, _, ok := findTask(sp, slug)
	if !ok {
		return apiControl{}, notThere
	}
	if s.Tasks == nil {
		return apiControl{}, &refusal{Code: codeUnavailable, Message: "Task control is not configured."}
	}
	// The species can have a task that this plant, for where it is, does not.
	if _, err := s.plantControl(c.Context(), c.Household, p, sp, slug); err != nil {
		return apiControl{}, err
	}
	task, errs := in.control(p.ID, slug, kind)
	if err := errs.refusal(); err != nil {
		return apiControl{}, err
	}
	if _, err := s.Tasks.Upsert(c.Context(), c.Household.ID, task); err != nil {
		return apiControl{}, fmt.Errorf("saving care task: %w", err)
	}
	ctl, err := s.plantControl(c.Context(), c.Household, p, sp, slug)
	if err != nil {
		return apiControl{}, err
	}
	return apiControlFrom(ctl), nil
}

func (s *Server) plantControl(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species, slug string) (control, error) {
	controls, err := s.plantControls(ctx, hh, p, sp)
	if err != nil {
		return control{}, err
	}
	for _, ctl := range controls {
		if ctl.Slug == slug {
			return ctl, nil
		}
	}
	return control{}, notThere
}
