package web

import (
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// PlantRepo is the plant persistence the UI needs. *store.PlantRepo satisfies it.
type PlantRepo interface {
	Create(ctx context.Context, hh domain.HouseholdID, p domain.Plant) (domain.Plant, error)
	Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Plant, error)
	Update(ctx context.Context, hh domain.HouseholdID, p domain.Plant) error
	Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error
	List(ctx context.Context, hh domain.HouseholdID) ([]store.PlantWithSpecies, error)
}

// SpeciesRepo is the catalog the UI reads and edits. *store.SpeciesRepo satisfies it.
type SpeciesRepo interface {
	List(ctx context.Context) ([]domain.Species, error)
	Get(ctx context.Context, slug string) (domain.Species, error)
	Create(ctx context.Context, s domain.Species) error
	Update(ctx context.Context, s domain.Species) error
}

// CareEventRepo is the append-only care log. *store.CareEventRepo satisfies it.
type CareEventRepo interface {
	Add(ctx context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, error)
	Void(ctx context.Context, hh domain.HouseholdID, id int64) error
	LatestByKind(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error)
	LatestByKindForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error)
	SinceDate(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID, kind domain.TaskKind, from domain.Date) ([]domain.CareEvent, error)
}

// CareTaskRepo is the per-plant task control: enable, snooze, interval
// override. *store.CareTaskRepo satisfies it. Nil leaves every catalog task
// enabled, which is what a boot without the repo wired used to do implicitly.
type CareTaskRepo interface {
	List(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]store.CareTask, error)
	ListForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]store.CareTask, error)
	Upsert(ctx context.Context, hh domain.HouseholdID, t store.CareTask) (store.CareTask, error)
}

// RoomLister is the optional Tado room picker. climate.IndoorClimateProvider satisfies it.
type RoomLister interface {
	Rooms(ctx context.Context, hh domain.HouseholdID) ([]climate.RoomClimate, error)
}

// EnvFunc builds the environment series for a plant. Nil means empty EnvSeries.
type EnvFunc func(ctx context.Context, hh domain.HouseholdID, plant domain.Plant, species domain.Species) care.EnvSeries

var (
	_ PlantRepo     = (*store.PlantRepo)(nil)
	_ SpeciesRepo   = (*store.SpeciesRepo)(nil)
	_ CareEventRepo = (*store.CareEventRepo)(nil)
	_ CareTaskRepo  = (*store.CareTaskRepo)(nil)
	_ RoomLister    = (*climate.NoopClimate)(nil)
)

// Server is the plant tracker UI. Health routes stay on RegisterHealth.
type Server struct {
	// Household names the household a request acts for (SPEC §17).
	Household func(*http.Request) (domain.HouseholdID, error)

	Plants   PlantRepo
	Species  SpeciesRepo
	Events   CareEventRepo
	Tasks    CareTaskRepo
	Clock    care.Clock
	Location *time.Location
	// WriteToken, when non-empty, is required as Authorization: Bearer on POSTs.
	WriteToken string
	Rooms      RoomLister
	// LastDigestFailed, when non-nil, drives the failed-digest banner.
	// NotificationRepo has no "last digest" query; cmd injects this.
	LastDigestFailed func(context.Context, domain.HouseholdID) bool
	Env              EnvFunc
	// Drafter drafts new species with a model. Nil, or a species.NoopDrafter,
	// disables drafting and leaves the manual form as the only way in.
	Drafter species.Drafter

	// Settings (C11). Nil optional seams render a disabled explanation, not a 500.
	Tado              TadoLinker
	Notifier          notify.Notifier
	BaseURL           string
	WeatherAge        WeatherAge
	Weather           WeatherSeries
	LocationKey       string
	Scheduler         SchedulerStat
	LastNotifications func(context.Context, domain.HouseholdID) (NotificationSnapshot, error)

	pages      map[string]*template.Template
	tadoFlows  *tadoFlows
	drafts     *draftStore
	draftLimit *draftLimits
}

// NewServer copies opts, parses embedded templates, and defaults a nil Location to UTC.
// Clock and Household must be non-nil; cmd passes a wall clock and its resolver.
func NewServer(opts Server) *Server {
	if opts.Clock == nil {
		panic("web.NewServer: Clock is required")
	}
	if opts.Household == nil {
		panic("web.NewServer: Household is required")
	}
	s := opts
	if s.Location == nil {
		s.Location = time.UTC
	}
	s.pages = parsePages()
	s.tadoFlows = newTadoFlows()
	s.drafts = newDraftStore()
	s.draftLimit = newDraftLimits(draftsPerHour)
	return &s
}

// Register mounts UI routes only. cmd already calls RegisterHealth.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.read(s.dashboard))
	mux.HandleFunc("GET /plants", s.read(s.listPlants))
	mux.HandleFunc("GET /plants/new", s.read(s.newPlantGET))
	mux.HandleFunc("POST /plants/new", s.write(s.newPlantPOST))
	mux.HandleFunc("GET /plants/{id}", s.read(s.plantDetail))
	mux.HandleFunc("GET /plants/{id}/edit", s.read(s.editPlantGET))
	mux.HandleFunc("POST /plants/{id}/edit", s.write(s.editPlantPOST))
	mux.HandleFunc("POST /plants/{id}/delete", s.write(s.deletePlant))
	mux.HandleFunc("POST /plants/{id}/care/{slug}", s.write(s.logCare))
	mux.HandleFunc("POST /plants/{id}/tasks/{slug}", s.write(s.updateTask))
	mux.HandleFunc("POST /events/{id}/void", s.write(s.voidEvent))

	mux.HandleFunc("GET /species", s.read(s.speciesList))
	mux.HandleFunc("GET /species/new", s.read(s.newSpeciesGET))
	mux.HandleFunc("POST /species/new", s.write(s.createSpeciesPOST))
	mux.HandleFunc("POST /species/draft", s.write(s.draftPOST))
	mux.HandleFunc("GET /drafts/{id}", s.read(s.draftGET))
	mux.HandleFunc("GET /species/{slug}/edit", s.read(s.editSpeciesGET))
	mux.HandleFunc("POST /species/{slug}/edit", s.write(s.editSpeciesPOST))
	s.registerSettings(mux)
	mux.Handle("GET /static/", noIndex(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.FileServer(http.FS(staticFS)).ServeHTTP(w, r)
	}))
}

// scopedHandler is a route that acts for one household.
type scopedHandler func(http.ResponseWriter, *http.Request, domain.HouseholdID)

func (s *Server) read(next scopedHandler) http.HandlerFunc {
	return s.scoped(false, next)
}

func (s *Server) write(next scopedHandler) http.HandlerFunc {
	return s.scoped(true, next)
}

func (s *Server) scoped(requireWrite bool, next scopedHandler) http.HandlerFunc {
	return noIndex(func(w http.ResponseWriter, r *http.Request) {
		hh, err := s.Household(r)
		if err != nil {
			slog.Error("resolving household", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if requireWrite && s.WriteToken != "" && r.Header.Get("Authorization") != "Bearer "+s.WriteToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r, hh)
	})
}

func (s *Server) loc() *time.Location {
	if s.Location == nil {
		return time.UTC
	}
	return s.Location
}

func (s *Server) today() domain.Date {
	return domain.TodayIn(s.Clock.Now(), s.loc())
}

func (s *Server) digestFailed(ctx context.Context, hh domain.HouseholdID) bool {
	if s.LastDigestFailed == nil {
		return false
	}
	return s.LastDigestFailed(ctx, hh)
}

func (s *Server) envFor(ctx context.Context, hh domain.HouseholdID, p domain.Plant, sp domain.Species) care.EnvSeries {
	if s.Env == nil {
		return care.EnvSeries{}
	}
	return s.Env(ctx, hh, p, sp)
}

func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}
