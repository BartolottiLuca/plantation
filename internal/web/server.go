package web

import (
	"context"
	"html/template"
	"net/http"
	"sync"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/limit"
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
	List(ctx context.Context, hh domain.HouseholdID) ([]domain.Species, error)
	Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Species, error)
	FindBySlug(ctx context.Context, hh domain.HouseholdID, slug string) (domain.Species, error)
	Create(ctx context.Context, hh domain.HouseholdID, s domain.Species) (domain.Species, error)
	Update(ctx context.Context, hh domain.HouseholdID, s domain.Species) error
	// The shared catalog is the operator's: only for an Actor who is.
	CreateShared(ctx context.Context, s domain.Species) (domain.Species, error)
	UpdateShared(ctx context.Context, s domain.Species) error
}

// CareEventRepo is the append-only care log. *store.CareEventRepo satisfies it.
type CareEventRepo interface {
	Add(ctx context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, error)
	Void(ctx context.Context, hh domain.HouseholdID, id int64) error
	LatestByKind(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error)
	LatestByKindForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]domain.CareEvent, error)
	History(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]domain.CareEvent, error)
	AddOnce(ctx context.Context, hh domain.HouseholdID, e domain.CareEvent) (domain.CareEvent, bool, error)
	VoidUID(ctx context.Context, hh domain.HouseholdID, plantID, uid uuid.UUID) error
}

// CareTaskRepo is the per-plant task control: enable, snooze, interval
// override. *store.CareTaskRepo satisfies it. Nil leaves every catalog task
// enabled, which is what a boot without the repo wired used to do implicitly.
type CareTaskRepo interface {
	List(ctx context.Context, hh domain.HouseholdID, plantID uuid.UUID) ([]store.CareTask, error)
	ListForPlants(ctx context.Context, hh domain.HouseholdID, plantIDs []uuid.UUID) (map[uuid.UUID][]store.CareTask, error)
	Upsert(ctx context.Context, hh domain.HouseholdID, t store.CareTask) (store.CareTask, error)
}

// RoomRepo is a household's rooms. *store.RoomRepo satisfies it.
type RoomRepo interface {
	List(ctx context.Context, hh domain.HouseholdID) ([]domain.Room, error)
	Get(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) (domain.Room, error)
	Create(ctx context.Context, hh domain.HouseholdID, r domain.Room) (domain.Room, error)
	Update(ctx context.Context, hh domain.HouseholdID, r domain.Room) (domain.Room, error)
	Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error
}

// RoomClimate is what the rooms have measured. *store.ClimateRepo satisfies it.
type RoomClimate interface {
	LatestSamples(ctx context.Context, hh domain.HouseholdID) (map[uuid.UUID]store.ClimateSample, error)
	AddSamples(ctx context.Context, hh domain.HouseholdID, samples []store.ClimateSample) (int, error)
}

// HouseholdTokens is what scripts prove their household with.
// *store.HouseholdTokenRepo satisfies it.
type HouseholdTokens interface {
	List(ctx context.Context, hh domain.HouseholdID) ([]store.HouseholdToken, error)
	Create(ctx context.Context, hh domain.HouseholdID, name string, tokenHash []byte) (store.HouseholdToken, error)
	Delete(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error
	Household(ctx context.Context, tokenHash []byte, now time.Time) (domain.HouseholdID, error)
}

// TadoRooms is the rooms of a linked Tado home. climate.IndoorClimateProvider satisfies it.
type TadoRooms interface {
	Rooms(ctx context.Context, hh domain.HouseholdID) ([]climate.RoomClimate, error)
}

// DraftLedger is what drafting has cost, and who used it. *store.DraftRepo
// satisfies it.
type DraftLedger interface {
	Start(ctx context.Context, hh domain.HouseholdID, d store.NewDraft) (uuid.UUID, error)
	Finish(ctx context.Context, hh domain.HouseholdID, id uuid.UUID, end store.DraftEnd) error
	Count(ctx context.Context, hh domain.HouseholdID, since, now time.Time) (int, error)
	Spent(ctx context.Context, now time.Time) (int64, error)
}

// EnvFunc builds the environment series for a plant. Nil means empty EnvSeries.
type EnvFunc func(ctx context.Context, hh domain.Household, plant domain.Plant, species domain.Species) care.EnvSeries

// SettingsRepo saves a household's settings; Server.Actor reads them.
// *store.HouseholdRepo satisfies it.
type SettingsRepo interface {
	UpdateSettings(ctx context.Context, hh domain.HouseholdID, settings domain.HouseholdSettings) error
}

// NotificationTargets sets, removes and asks after a household's webhook. It
// leaves out the method that reads the URL, so no page can show it (SPEC §18).
// *store.NotificationTargetRepo satisfies it.
type NotificationTargets interface {
	HasWebhook(ctx context.Context, hh domain.HouseholdID) (bool, error)
	SetWebhook(ctx context.Context, hh domain.HouseholdID, url string) error
	ClearWebhook(ctx context.Context, hh domain.HouseholdID) error
}

var (
	_ SettingsRepo        = (*store.HouseholdRepo)(nil)
	_ NotificationTargets = (*store.NotificationTargetRepo)(nil)
	_ PlantRepo           = (*store.PlantRepo)(nil)
	_ SpeciesRepo         = (*store.SpeciesRepo)(nil)
	_ CareEventRepo       = (*store.CareEventRepo)(nil)
	_ CareTaskRepo        = (*store.CareTaskRepo)(nil)
	_ RoomRepo            = (*store.RoomRepo)(nil)
	_ RoomClimate         = (*store.ClimateRepo)(nil)
	_ HouseholdTokens     = (*store.HouseholdTokenRepo)(nil)
	_ TadoRooms           = (*climate.NoopClimate)(nil)
)

// Server is the plant tracker UI. Health routes stay on RegisterHealth.
type Server struct {
	// Actor resolves who a request acts as, household settings included (SPEC
	// §17, §18). Every page shows dates in the household's timezone.
	Actor func(*http.Request) (Actor, error)

	// Identity is nil while sign-in is off; Users and Members are used only while
	// it is on.
	Identity Identity
	Users    Users
	Members  Members

	Plants  PlantRepo
	Species SpeciesRepo
	Events  CareEventRepo
	Tasks   CareTaskRepo
	Clock   care.Clock
	// WriteToken, when non-empty, is required as Authorization: Bearer on POSTs.
	WriteToken string
	Rooms      RoomRepo
	Climate    RoomClimate
	Tokens     HouseholdTokens
	// TadoRooms is nil while Tado is off.
	TadoRooms TadoRooms
	// LastDigestFailed, when non-nil, drives the failed-digest banner.
	// NotificationRepo has no "last digest" query; cmd injects this.
	LastDigestFailed func(context.Context, domain.HouseholdID) bool
	Env              EnvFunc
	// Drafter drafts new species with a model. Nil, or a species.NoopDrafter,
	// disables drafting and leaves the manual form as the only way in.
	Drafter species.Drafter
	// Drafts and DraftBudgetMicros bound what Drafter may cost (SPEC §16).
	Drafts            DraftLedger
	DraftBudgetMicros int64

	Settings SettingsRepo
	Targets  NotificationTargets

	// Settings pages (C11). Nil optional seams render a disabled explanation, not a 500.
	Tado              TadoLinker
	Notifier          notify.Notifier
	BaseURL           string
	WeatherAge        WeatherAge
	Weather           WeatherSeries
	Scheduler         SchedulerStat
	LastNotifications func(context.Context, domain.HouseholdID) (NotificationSnapshot, error)

	pages      map[string]*template.Template
	tadoFlows  *tadoFlows
	drafts     *draftStore
	draftLimit *limit.Limiter[domain.HouseholdID]

	document func() apiDocumentBody

	cookies     cookieJar
	crossOrigin *http.CrossOriginProtection
}

// NewServer copies opts and parses embedded templates.
// Clock and Actor must be non-nil; cmd passes a wall clock and its resolver.
func NewServer(opts Server) *Server {
	if opts.Clock == nil {
		panic("web.NewServer: Clock is required")
	}
	if opts.Actor == nil {
		panic("web.NewServer: Actor is required")
	}
	s := opts
	s.pages = parsePages()
	s.tadoFlows = newTadoFlows()
	s.drafts = newDraftStore()
	s.draftLimit = limit.PerHour[domain.HouseholdID](draftsPerHour)
	s.document = sync.OnceValue(func() apiDocumentBody { return openAPI(apiRoutes()) })
	s.cookies = newCookieJar(s.BaseURL)
	s.crossOrigin = newCrossOrigin(s.BaseURL)
	return &s
}

// Mux is the part of *http.ServeMux that Register uses.
type Mux interface {
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

// Register mounts UI routes only. cmd already calls RegisterHealth.
func (s *Server) Register(mux Mux) {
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

	mux.HandleFunc("GET /species", s.readAs(s.speciesList))
	mux.HandleFunc("GET /species/new", s.readAs(s.newSpeciesGET))
	mux.HandleFunc("POST /species/new", s.writeAs(s.createSpeciesPOST))
	mux.HandleFunc("POST /species/draft", s.writeAs(s.draftPOST))
	mux.HandleFunc("GET /drafts/{id}", s.readAs(s.draftGET))
	mux.HandleFunc("GET /species/{id}/edit", s.readAs(s.editSpeciesGET))
	mux.HandleFunc("POST /species/{id}/edit", s.writeAs(s.editSpeciesPOST))
	s.registerSettings(mux)
	s.registerRooms(mux)
	s.registerAccounts(mux)
	s.registerAPI(mux)
	mux.HandleFunc("GET /static/", s.guard(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		http.FileServer(http.FS(staticFS)).ServeHTTP(w, r)
	}))
}

func (s *Server) today(hh domain.Household) domain.Date {
	return domain.TodayIn(s.Clock.Now(), hh.Settings.Zone)
}

func (s *Server) digestFailed(ctx context.Context, hh domain.Household) bool {
	if s.LastDigestFailed == nil {
		return false
	}
	return s.LastDigestFailed(ctx, hh.ID)
}

func (s *Server) envFor(ctx context.Context, hh domain.Household, p domain.Plant, sp domain.Species) care.EnvSeries {
	if s.Env == nil {
		return care.EnvSeries{}
	}
	return s.Env(ctx, hh, p, sp)
}

func isHTMX(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}
