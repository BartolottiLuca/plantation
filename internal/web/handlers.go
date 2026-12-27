package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

type dashboardData struct {
	page
	NoPlants bool
	Quiet    bool
	Overdue  []taskView
	DueToday []taskView
	Upcoming []taskView
}

type plantListRow struct {
	ID          uuid.UUID
	Name        string
	Place       string
	Location    string
	Status      string
	Summary     string
	Retired     bool
	SpeciesName string
}

type plantListData struct {
	page
	Plants []plantListRow
}

type detailData struct {
	page
	Plant    domain.Plant
	Species  domain.Species
	Retired  bool
	Missing  bool
	EmptyEnv bool
	Water    explPanel
	Tasks    []taskView
	Controls []controlView
	Events   []eventView
	PlantID  string
}

type formData struct {
	page
	Heading      string
	Action       string
	Submit       string
	Form         plantForm
	Species      []domain.Species
	Rooms        []domain.Room
	AdvancedOpen bool
	// New is the add form; after that, a watering is logged from the plant page.
	New               bool
	Today             string
	OldestLastWatered string
	// Drafted is a species just added from an AI draft without review; the form
	// says so and links to it.
	Drafted *domain.Species
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	ctx := r.Context()
	rows, err := s.activeRows(ctx, hh)
	if err != nil {
		s.internal(w, hh, "listing plants", err)
		return
	}
	data := dashboardData{page: s.page(r, hh, "dashboard"), NoPlants: len(rows) == 0}
	if data.NoPlants {
		s.render(w, http.StatusOK, "dashboard.html", data)
		return
	}
	tasks, err := s.scheduleRows(ctx, hh, rows)
	if err != nil {
		s.internal(w, hh, "scheduling dashboard", err)
		return
	}
	data.Overdue, data.DueToday, data.Upcoming = groupDashboard(s.today(hh), tasks)
	data.Quiet = len(data.Overdue)+len(data.DueToday)+len(data.Upcoming) == 0
	s.render(w, http.StatusOK, "dashboard.html", data)
}

func (s *Server) listPlants(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	ctx := r.Context()
	rows, err := s.activeRows(ctx, hh)
	if err != nil {
		s.internal(w, hh, "listing plants", err)
		return
	}
	data := plantListData{page: s.page(r, hh, "plants"), Plants: make([]plantListRow, 0, len(rows))}
	for _, row := range rows {
		tasks, err := s.schedulePlant(ctx, hh, row.Plant, row.Species)
		if err != nil {
			s.internal(w, hh, "scheduling plant", err)
			return
		}
		st, summary := worstStatus(tasks)
		data.Plants = append(data.Plants, plantListRow{
			ID:          row.Plant.ID,
			Name:        row.Plant.Name,
			Place:       row.Plant.Place,
			Location:    string(row.Plant.Location),
			Status:      statusLabel(st),
			Summary:     summary,
			Retired:     row.Species.Retired,
			SpeciesName: row.Species.CommonName,
		})
	}
	s.render(w, http.StatusOK, "plants.html", data)
}

func (s *Server) newPlantGET(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	f := blankForm(s.today(hh))
	if rooms, err := s.Rooms.List(r.Context(), hh.ID); err != nil {
		s.internal(w, hh, "listing rooms", err)
		return
	} else if len(rooms) == 1 {
		f.RoomID = rooms[0].ID.String()
	}
	var drafted *domain.Species
	// Arriving from "add a species": select it. Where this plant lives is asked
	// here, on the plant, because the species does not decide it.
	if id, err := uuid.Parse(r.URL.Query().Get("species")); err == nil {
		if sp, err := s.Species.Get(r.Context(), hh.ID, id); err == nil && !sp.Retired {
			f.SpeciesID = sp.ID.String()
			if r.URL.Query().Get("drafted") == "1" && sp.Origin == domain.OriginAI {
				drafted = &sp
			}
		}
	}
	s.renderFormWith(w, r, hh, http.StatusOK, "Add a plant", "/plants/new", "Add plant", f, "", drafted)
}

func (s *Server) newPlantPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	f := parsePlantForm(r)
	now := s.Clock.Now()
	p := domain.Plant{Active: true, AcquiredAt: &now}
	watered := f.lastWatered(now, hh.Settings.Zone)
	errs, err := s.checkPlant(r.Context(), hh, f.input(), &p)
	if err != nil {
		s.internal(w, hh, "checking plant", err)
		return
	}
	if f.refuse(errs); !f.ok() {
		s.renderForm(w, r, hh, http.StatusBadRequest, "Add a plant", "/plants/new", "Add plant", f, "")
		return
	}
	created, err := s.createPlant(r.Context(), hh, p, watered, "web")
	if err != nil {
		s.internal(w, hh, "adding plant", err)
		return
	}
	s.redirect(w, r, "/plants/"+created.ID.String())
}

func (s *Server) plantDetail(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	p, ok := s.loadActive(w, r, hh)
	if !ok {
		return
	}
	ctx := r.Context()
	sp, missing, err := s.loadSpecies(ctx, hh, p.SpeciesID)
	if err != nil {
		s.internal(w, hh, "loading species", err)
		return
	}
	tasks, err := s.schedulePlant(ctx, hh, p, sp)
	if err != nil {
		s.internal(w, hh, "scheduling plant", err)
		return
	}
	events, err := s.history(ctx, hh, p, sp)
	if err != nil {
		s.internal(w, hh, "loading care history", err)
		return
	}
	action := r.URL.Query().Get("action")
	views := make([]taskView, 0, len(tasks))
	for _, t := range tasks {
		v := taskOf(t)
		v.Preselected = action != "" && t.Slug == action
		views = append(views, v)
	}
	controls, err := s.taskControlViews(ctx, hh, p, sp)
	if err != nil {
		s.internal(w, hh, "loading task controls", err)
		return
	}
	water := waterPanel(tasks)
	s.render(w, http.StatusOK, "detail.html", detailData{
		page:     s.page(r, hh, "plants"),
		Plant:    p,
		Species:  sp,
		Retired:  sp.Retired,
		Missing:  missing,
		EmptyEnv: water.EmptyEnv,
		Water:    water,
		Tasks:    views,
		Controls: controls,
		Events:   events,
		PlantID:  p.ID.String(),
	})
}

func (s *Server) editPlantGET(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	p, ok := s.loadActive(w, r, hh)
	if !ok {
		return
	}
	s.renderForm(w, r, hh, http.StatusOK, "Edit "+p.Name, "/plants/"+p.ID.String()+"/edit", "Save", formFromPlant(p), p.ID.String())
}

func (s *Server) editPlantPOST(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	p, ok := s.loadActive(w, r, hh)
	if !ok {
		return
	}
	f := parsePlantForm(r)
	errs, err := s.checkPlant(r.Context(), hh, f.input(), &p)
	if err != nil {
		s.internal(w, hh, "checking plant", err)
		return
	}
	if f.refuse(errs); !f.ok() {
		s.renderForm(w, r, hh, http.StatusBadRequest, "Edit "+p.Name, "/plants/"+p.ID.String()+"/edit", "Save", f, p.ID.String())
		return
	}
	if err := s.Plants.Update(r.Context(), hh.ID, p); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "updating plant", err)
		return
	}
	s.redirect(w, r, "/plants/"+p.ID.String())
}

func (s *Server) deletePlant(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := s.Plants.Delete(r.Context(), hh.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "deleting plant", err)
		return
	}
	s.redirect(w, r, "/plants")
}

func (s *Server) logCare(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	p, ok := s.loadActive(w, r, hh)
	if !ok {
		return
	}
	ctx := r.Context()
	sp, missing, err := s.loadSpecies(ctx, hh, p.SpeciesID)
	if err != nil {
		s.internal(w, hh, "loading species", err)
		return
	}
	if missing {
		http.Error(w, "species is missing from the catalog", http.StatusBadRequest)
		return
	}
	slug := r.PathValue("slug")
	kind, _, ok := findTask(sp, slug)
	if !ok {
		http.Error(w, "unknown care task", http.StatusBadRequest)
		return
	}
	if _, err := s.Events.Add(ctx, hh.ID, domain.CareEvent{
		PlantID:  p.ID,
		Kind:     kind,
		TaskSlug: &slug,
		DoneAt:   s.Clock.Now(),
		Source:   "web",
	}); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "logging care event", err)
		return
	}
	if isHTMX(r) {
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/plants/"+p.ID.String(), http.StatusSeeOther)
}

func (s *Server) voidEvent(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		s.notFound(w)
		return
	}
	if err := s.Events.Void(r.Context(), hh.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "voiding care event", err)
		return
	}
	if isHTMX(r) {
		w.WriteHeader(http.StatusOK)
		return
	}
	if pid := r.FormValue("plant_id"); pid != "" {
		http.Redirect(w, r, "/plants/"+pid, http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) renderForm(w http.ResponseWriter, r *http.Request, hh domain.Household, status int, heading, action, submit string, f plantForm, plantID string) {
	s.renderFormWith(w, r, hh, status, heading, action, submit, f, plantID, nil)
}

func (s *Server) renderFormWith(w http.ResponseWriter, r *http.Request, hh domain.Household, status int, heading, action, submit string, f plantForm, plantID string, drafted *domain.Species) {
	species, err := s.pickerSpecies(r.Context(), hh, f.SpeciesID)
	if err != nil {
		s.internal(w, hh, "listing species", err)
		return
	}
	rooms, err := s.Rooms.List(r.Context(), hh.ID)
	if err != nil {
		s.internal(w, hh, "listing rooms", err)
		return
	}
	nav := "add"
	if plantID != "" {
		nav = "plants"
	}
	today := s.today(hh)
	s.render(w, status, "form.html", formData{
		page:              s.page(r, hh, nav),
		Heading:           heading,
		Action:            action,
		Submit:            submit,
		Form:              f,
		Species:           species,
		Rooms:             rooms,
		AdvancedOpen:      f.advancedOpen(),
		Drafted:           drafted,
		New:               plantID == "",
		Today:             today.String(),
		OldestLastWatered: today.AddDays(-lastWateredMaxAgeDays).String(),
	})
}

func (s *Server) redirect(w http.ResponseWriter, r *http.Request, dest string) {
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", dest)
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func parseID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return uuid.Nil, false
	}
	return id, true
}

func (s *Server) loadActive(w http.ResponseWriter, r *http.Request, hh domain.Household) (domain.Plant, bool) {
	id, ok := parseID(w, r)
	if !ok {
		return domain.Plant{}, false
	}
	p, err := s.Plants.Get(r.Context(), hh.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return domain.Plant{}, false
		}
		s.internal(w, hh, "loading plant", err)
		return domain.Plant{}, false
	}
	if !p.Active {
		s.notFound(w)
		return domain.Plant{}, false
	}
	return p, true
}

func (s *Server) loadSpecies(ctx context.Context, hh domain.Household, id uuid.UUID) (domain.Species, bool, error) {
	sp, err := s.Species.Get(ctx, hh.ID, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return domain.Species{}, true, nil
		}
		return domain.Species{}, false, err
	}
	return sp, false, nil
}

// updateTask writes the per-plant control row the digest and the dashboard
// both read. An empty interval_days or snooze_until clears that override
// rather than leaving a stale one in place.
func (s *Server) updateTask(w http.ResponseWriter, r *http.Request, hh domain.Household) {
	p, ok := s.loadActive(w, r, hh)
	if !ok {
		return
	}
	ctx := r.Context()
	sp, missing, err := s.loadSpecies(ctx, hh, p.SpeciesID)
	if err != nil {
		s.internal(w, hh, "loading species", err)
		return
	}
	if missing {
		http.Error(w, "species is missing from the catalog", http.StatusBadRequest)
		return
	}
	slug := r.PathValue("slug")
	kind, _, ok := findTask(sp, slug)
	if !ok {
		http.Error(w, "unknown care task", http.StatusBadRequest)
		return
	}
	if s.Tasks == nil {
		http.Error(w, "task control is not configured", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "malformed form", http.StatusBadRequest)
		return
	}

	in := taskInput{Enabled: r.FormValue("enabled") != ""}
	if raw := strings.TrimSpace(r.FormValue("interval_days")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			http.Error(w, badTaskInterval, http.StatusBadRequest)
			return
		}
		in.IntervalDays = &n
	}
	if raw := strings.TrimSpace(r.FormValue("snooze_until")); raw != "" {
		d, err := domain.ParseDate(raw)
		if err != nil {
			http.Error(w, "snooze_until must be a date as YYYY-MM-DD", http.StatusBadRequest)
			return
		}
		in.SnoozeUntil = &d
	}
	t, errs := in.control(p.ID, slug, kind)
	if msg := errs["interval_days"]; msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if _, err := s.Tasks.Upsert(ctx, hh.ID, t); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.notFound(w)
			return
		}
		s.internal(w, hh, "saving care task", err)
		return
	}
	s.redirect(w, r, "/plants/"+p.ID.String())
}
