package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	_ "time/tzdata"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate/tado"
	"github.com/BartolottiLuca/plantation/internal/config"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/BartolottiLuca/plantation/internal/notify"
	"github.com/BartolottiLuca/plantation/internal/scheduler"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/BartolottiLuca/plantation/internal/weather"
	"github.com/BartolottiLuca/plantation/internal/web"
)

// wallClock is cmd's one clock of record. Packages take a Clock; they
// must not call time.Now themselves (AGENTS.md).
type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

var _ care.Clock = wallClock{}
var _ tado.Clock = wallClock{}

// dbGate lets /healthz come up before Postgres. /readyz pings only after Open+Migrate.
type dbGate struct {
	mu   sync.RWMutex
	pool *pgxpool.Pool
}

func (g *dbGate) set(p *pgxpool.Pool) {
	g.mu.Lock()
	g.pool = p
	g.mu.Unlock()
}

func (g *dbGate) get() *pgxpool.Pool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.pool
}

func (g *dbGate) ping(ctx context.Context) error {
	p := g.get()
	if p == nil {
		return errors.New("database not connected")
	}
	return p.Ping(ctx)
}

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: plantation <command>")
		fmt.Fprintln(os.Stderr, "commands: serve, backfill-weather, send-test-digest, sign-in-link")
		return 2
	}
	switch args[0] {
	case "serve":
		return serve()
	case "backfill-weather":
		return backfillWeather(args[1:])
	case "send-test-digest":
		return sendTestDigest(args[1:])
	case "sign-in-link":
		return signInLink(args[1:], os.Stdout)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", args[0])
		return 2
	}
}

func serve() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}

	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel})
	log := slog.New(h)
	slog.SetDefault(log)

	ln, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		log.Error("listen", "err", err)
		return 1
	}

	mux := http.NewServeMux()
	db := &dbGate{}
	var accounts atomic.Pointer[identity.Service]
	web.RegisterHealth(mux, db.ping)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	go func() {
		pool, err := store.Open(ctx, cfg.DatabaseURL, log)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("database open", "err", err)
			}
			return
		}
		if err := prepareDatabase(ctx, pool, cfg.Seeds, log); err != nil {
			log.Error("preparing database", "err", err)
			pool.Close()
			return
		}
		if err := prepareAccounts(ctx, pool, cfg.SignIn, log); err != nil {
			log.Error("preparing accounts", "err", err)
			pool.Close()
			return
		}
		people := newIdentity(pool, cfg, wallClock{})
		accounts.Store(people)

		// Mount UI and start the scheduler before flipping /readyz so a
		// ready pod already has routes and the tick is running.
		loop, ui := newRuntime(pool, cfg, people, wallClock{}, weather.NewClient(), log)
		ui.Register(mux)
		go loop.Run(ctx)
		db.set(pool)
		log.Info("database ready")
	}()

	log.Info("plantation started",
		"version", web.Version,
		"commit", web.Commit,
		"http_addr", ln.Addr().String(),
		"weather_enabled", cfg.WeatherEnabled,
		"tado_enabled", cfg.TadoEnabled,
		"discord_enabled", cfg.DiscordEnabled,
		"sign_in_enabled", cfg.SignIn.Enabled,
		"sign_in_by_email", cfg.SignIn.Enabled && cfg.SignIn.SMTP.Host != "",
		"sign_in_by_google", cfg.SignIn.Enabled && cfg.SignIn.GoogleClientID != "",
		"sign_up_open", cfg.SignIn.Enabled && cfg.SignIn.SignUpOpen,
	)

	select {
	case <-ctx.Done():
	case err := <-errCh:
		if err != nil {
			log.Error("http server", "err", err)
			return 1
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", "err", err)
		return 1
	}
	if people := accounts.Load(); people != nil {
		waitUntil(shutdownCtx, people.Wait)
	}
	if p := db.get(); p != nil {
		p.Close()
	}
	log.Info("plantation stopped")
	return 0
}

// waitUntil returns when wait does, or when ctx ends first.
func waitUntil(ctx context.Context, wait func()) {
	done := make(chan struct{})
	go func() {
		wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// newIdentity returns nil while sign-in is off.
func newIdentity(pool *pgxpool.Pool, cfg config.Config, clk care.Clock) *identity.Service {
	in := cfg.SignIn
	if !in.Enabled {
		return nil
	}
	opts := identity.Options{
		Users:      store.NewUserRepo(pool),
		Sessions:   store.NewSessionRepo(pool),
		Clock:      clk,
		BaseURL:    cfg.BaseURL,
		Operator:   in.Operator,
		SignUpOpen: in.SignUpOpen,
	}
	if m := in.SMTP; m.Host != "" {
		opts.Mailer = &identity.SMTPMailer{
			Host: m.Host, Port: m.Port, Username: m.Username, Password: m.Password, From: m.From, Clock: clk,
		}
	}
	if in.GoogleClientID != "" {
		opts.Google = &identity.Google{ClientID: in.GoogleClientID, ClientSecret: in.GoogleClientSecret}
	}
	return identity.New(opts)
}

// newRuntime wires the scheduler and the UI and starts neither. The clock and
// the weather provider are arguments so a test can run the real thing. people is
// nil while sign-in is off.
func newRuntime(pool *pgxpool.Pool, cfg config.Config, people *identity.Service, clk care.Clock, forecast weather.WeatherProvider, log *slog.Logger) (*scheduler.Loop, *web.Server) {
	householdRepo := store.NewHouseholdRepo(pool)
	targetRepo := store.NewNotificationTargetRepo(pool)
	plantRepo := store.NewPlantRepo(pool)
	eventRepo := store.NewCareEventRepo(pool)
	// One repo, both readers: the dashboard and the digest must apply the
	// same per-plant task controls or they can disagree about what is due.
	taskRepo := store.NewCareTaskRepo(pool)
	climateRepo := store.NewClimateRepo(pool)
	roomRepo := store.NewRoomRepo(pool)
	tokenRepo := store.NewTadoTokenRepo(pool)

	var weatherSvc *weather.Service
	var weatherRepo *store.WeatherRepo
	var weatherAge scheduler.WeatherAge
	if cfg.WeatherEnabled {
		weatherRepo = store.NewWeatherRepo(pool)
		weatherSvc = weather.NewService(forecast, weatherRepo, clk, log)
		weatherAge = weatherRepo
	}

	var auth *tado.Client
	var sampler *tado.Sampler
	if cfg.TadoEnabled {
		auth = tado.NewClient(tokenRepo, tado.WithClock(clk))
		sampler = tado.NewSampler(auth, climateRepo, roomRepo)
	}

	var notifier scheduler.Notifier = &notify.NoopNotifier{}
	var uiNotify notify.Notifier
	var sweeper scheduler.Sweeper
	if cfg.DiscordEnabled {
		outbox := notify.NewOutboxNotifier(store.NewNotificationRepo(pool), targetRepo, notify.WithNow(clk.Now))
		notifier = outbox
		sweeper = outbox
		uiNotify = outbox
	}

	loop := scheduler.New(scheduler.Loop{
		Clock:          clk,
		BaseURL:        cfg.BaseURL,
		WeatherEnabled: cfg.WeatherEnabled,
		TadoEnabled:    cfg.TadoEnabled,
		Lock:           scheduler.PoolLocker{Pool: pool},
		Households:     householdRepo,
		Weather:        weatherSource(weatherSvc),
		WAge:           weatherAge,
		Sampler:        asSampler(sampler),
		Token:          tokenRepo,
		Auth:           asAuth(auth),
		Plants:         plantRepo,
		Events:         eventRepo,
		Tasks:          taskRepo,
		Climate:        climateRepo,
		Rooms:          roomRepo,
		Notify:         notifier,
		Sweep:          sweeper,
		Retain:         store.NewRetentionRepo(pool),
		Log:            log,
	})

	drafter := newDrafter(cfg, clk, log)

	ui := web.Server{
		Drafter:           drafter,
		Drafts:            store.NewDraftRepo(pool),
		DraftBudgetMicros: cfg.DraftBudgetMicros,

		Plants:     plantRepo,
		Species:    store.NewSpeciesRepo(pool),
		Events:     eventRepo,
		Tasks:      taskRepo,
		Clock:      clk,
		Settings:   householdRepo,
		Targets:    targetRepo,
		WriteToken: cfg.WriteToken,
		Rooms:      roomRepo,
		Climate:    climateRepo,
		Tokens:     store.NewHouseholdTokenRepo(pool),
		TadoRooms:  tadoRooms(sampler),
		Env:        loop.PlantEnv,
		Tado:       tadoLinker(auth),
		Notifier:   uiNotify,
		BaseURL:    cfg.BaseURL,
		WeatherAge: webWeatherAge(weatherRepo),
		Weather:    weatherSeries(weatherSvc),
		Scheduler:  loop,
		Actor:      web.EveryoneIsTheOperator(householdRepo, domain.DefaultHouseholdID),
	}
	if people != nil {
		ui.Identity, ui.Users, ui.Members = people, store.NewUserRepo(pool), store.NewMemberRepo(pool)
		ui.Actor = web.WhoeverIsSignedIn(people, householdRepo, cfg.BaseURL)
	}
	return loop, web.NewServer(ui)
}

// newDrafter is a NoopDrafter without a key, or without the budget for one draft.
// The feature is then off, not broken: the species screens fall back to the
// manual form.
func newDrafter(cfg config.Config, clk care.Clock, log *slog.Logger) species.Drafter {
	budget := slog.Float64("monthly_budget_usd", float64(cfg.DraftBudgetMicros)/1e6)
	if cfg.OpenAIAPIKey == "" {
		log.Info("species drafting", "enabled", false)
		return species.NoopDrafter{}
	}
	drafter := species.NewOpenAIDrafter(cfg.OpenAIAPIKey, cfg.OpenAIModel, clk, log)
	model := drafter.Model()
	if most := species.Most(model); most > cfg.DraftBudgetMicros {
		log.Warn("species drafting is off: its budget is less than one draft can cost", budget, "one_draft_usd", float64(most)/1e6)
		return species.NoopDrafter{}
	}
	if !species.Priced(model) {
		log.Warn("no price is known for the drafting model, so its drafts are counted at the dearest known", "model", model)
	}
	log.Info("species drafting", "enabled", true, "model", model, budget)
	return drafter
}

// prepareDatabase migrates, then gives the default household its first settings
// from the seeds if it has none (SPEC §18). Every command that opens the
// database goes through it.
func prepareDatabase(ctx context.Context, pool *pgxpool.Pool, seeds config.Seeds, log *slog.Logger) error {
	if err := store.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("migrating: %w", err)
	}
	households := store.NewHouseholdRepo(pool)
	has, err := households.HasSettings(ctx, domain.DefaultHouseholdID)
	if err != nil {
		return err
	}
	if has {
		if len(seeds.Set) > 0 {
			log.Info("ignoring variables that only seed a new database; the settings page decides now", "variables", seeds.Set)
		}
		return nil
	}

	if seeds.Zone == nil {
		return errors.New("PLANTATION_TZ is required the first time: the household has no timezone yet")
	}
	settings := domain.HouseholdSettings{Zone: seeds.Zone, DigestHour: seeds.DigestHour}
	if seeds.Latitude != nil && seeds.Longitude != nil {
		settings.Coordinates = &domain.Coordinates{Lat: *seeds.Latitude, Lon: *seeds.Longitude}
	}
	var webhook string
	if seeds.DiscordWebhook != "" {
		if webhook, err = notify.ParseWebhook(seeds.DiscordWebhook); err != nil {
			return fmt.Errorf("PLANTATION_DISCORD_WEBHOOK_URL: %w", err)
		}
	}
	imported, err := households.ImportSettings(ctx, domain.DefaultHouseholdID, settings, webhook)
	if err != nil {
		return err
	}
	if imported {
		log.Info("household settings created from the environment", "variables", seeds.Set)
	}
	return nil
}

// prepareAccounts makes the operator a member of the default household at every
// boot with sign-in on, so that correcting a mistyped address is enough to get
// in (SPEC §19).
func prepareAccounts(ctx context.Context, pool *pgxpool.Pool, in config.SignIn, log *slog.Logger) error {
	bound, err := store.RowSecurityInForce(ctx, pool)
	if err != nil {
		return err
	}
	log.Info("row-level security", "in_force", bound)
	if !in.Enabled {
		return nil
	}
	if !bound {
		log.Warn("the database role sees every household whatever the policies say: connect as one that is not a superuser")
	}
	_, err = store.NewUserRepo(pool).EnsureMember(ctx, in.Operator, domain.DefaultHouseholdID)
	return err
}

func weatherSource(svc *weather.Service) scheduler.WeatherSource {
	if svc == nil {
		return nil
	}
	return svc
}

func tadoRooms(s *tado.Sampler) web.TadoRooms {
	if s == nil {
		return nil
	}
	return s
}

func asSampler(s *tado.Sampler) scheduler.Sampler {
	if s == nil {
		return nil
	}
	return s
}

func asAuth(c *tado.Client) scheduler.TokenRefresher {
	if c == nil {
		return nil
	}
	return c
}

func tadoLinker(c *tado.Client) web.TadoLinker {
	if c == nil {
		return nil
	}
	return c
}

func weatherSeries(s *weather.Service) web.WeatherSeries {
	if s == nil {
		return nil
	}
	return s
}

func webWeatherAge(r *store.WeatherRepo) web.WeatherAge {
	if r == nil {
		return nil
	}
	return r
}

// backfillWeather is a one-off wider fetch (default 30 days of history vs.
// Refresh's fixed 7, per SPEC.md §10.1) for recovering the cache after an
// outage longer than a week, or for giving a new location some history. It
// covers every location any household has. It opens and migrates its own pool rather than
// requiring serve to be running, since it is meant to be run by hand.
func backfillWeather(args []string) int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	if !cfg.WeatherEnabled {
		fmt.Fprintln(os.Stderr, "backfill-weather: weather is off (PLANTATION_WEATHER_ENABLED=false)")
		return 1
	}

	wideDays := 30
	if len(args) > 0 {
		n, err := strconv.Atoi(args[0])
		if err != nil || n <= 0 {
			fmt.Fprintf(os.Stderr, "backfill-weather: days must be a positive integer, got %q\n", args[0])
			return 2
		}
		wideDays = n
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	pool, err := store.Open(ctx, cfg.DatabaseURL, log)
	if err != nil {
		log.Error("database open", "err", err)
		return 1
	}
	defer pool.Close()
	if err := prepareDatabase(ctx, pool, cfg.Seeds, log); err != nil {
		log.Error("preparing database", "err", err)
		return 1
	}

	n, err := backfillLocations(ctx, pool, weather.NewClient(), wideDays)
	if err != nil {
		log.Error("backfill weather", "locations_done", n, "err", err)
		return 1
	}
	if n == 0 {
		fmt.Fprintln(os.Stderr, "backfill-weather: no household has a location")
		return 1
	}
	log.Info("weather backfill complete", "days", wideDays, "locations", n)
	return 0
}

// backfillLocations fetches each distinct location once and counts the ones
// that succeeded. One failure does not stop the rest.
func backfillLocations(ctx context.Context, pool *pgxpool.Pool, forecast weather.WeatherProvider, wideDays int) (int, error) {
	households, err := store.NewHouseholdRepo(pool).List(ctx)
	errs := []error{err}
	repo := store.NewWeatherRepo(pool)
	seen := map[string]bool{}
	done := 0
	for _, hh := range households {
		at := hh.Settings.Coordinates
		if at == nil || seen[at.Key()] {
			continue
		}
		seen[at.Key()] = true
		if err := weather.RunBackfill(ctx, forecast, repo, *at, wideDays); err != nil {
			errs = append(errs, fmt.Errorf("the location of household %s: %w", hh.ID, err))
			continue
		}
		done++
	}
	return done, errors.Join(errs...)
}

// sendTestDigest sends a single synthetic digest through the real Discord
// outbox (SendOnce's claim-then-send protocol, per SPEC.md §8), so an
// operator can verify a household's webhook end-to-end. It needs a
// live pool because OutboxNotifier's claim row lives in Postgres, same as
// the eventual scheduled sends.
func sendTestDigest(args []string) int {
	hh, ok := parseHouseholdArg(args)
	if !ok {
		return 2
	}

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	if !cfg.DiscordEnabled {
		fmt.Fprintln(os.Stderr, "send-test-digest: notifications are off (PLANTATION_DISCORD_ENABLED=false)")
		return 1
	}

	log := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: cfg.LogLevel}))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := store.Open(ctx, cfg.DatabaseURL, log)
	if err != nil {
		log.Error("database open", "err", err)
		return 1
	}
	defer pool.Close()
	if err := prepareDatabase(ctx, pool, cfg.Seeds, log); err != nil {
		log.Error("preparing database", "err", err)
		return 1
	}

	if _, err := store.NewHouseholdRepo(pool).Get(ctx, hh); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fmt.Fprintf(os.Stderr, "send-test-digest: no household with id %s\n", hh)
			return 2
		}
		log.Error("get household", "household_id", hh.String(), "err", err)
		return 1
	}

	targets := store.NewNotificationTargetRepo(pool)
	has, err := targets.HasWebhook(ctx, hh)
	if err != nil {
		log.Error("check notification target", "household_id", hh.String(), "err", err)
		return 1
	}
	if !has {
		fmt.Fprintf(os.Stderr, "send-test-digest: household %s has no Discord webhook; set one on its settings page\n", hh)
		return 1
	}

	notifier := notify.NewOutboxNotifier(store.NewNotificationRepo(pool), targets)
	// Pass time.Now explicitly rather than relying on RunSendTestDigest's
	// nil-fallback, so the clock read stays visibly owned by cmd (AGENTS.md:
	// "no time.Now() outside cmd").
	if err := notify.RunSendTestDigest(ctx, notifier, hh, cfg.BaseURL, time.Now); err != nil {
		log.Error("send test digest", "household_id", hh.String(), "err", err)
		return 1
	}
	log.Info("test digest sent", "household_id", hh.String())
	return 0
}

func parseHouseholdArg(args []string) (domain.HouseholdID, bool) {
	switch len(args) {
	case 0:
		return domain.DefaultHouseholdID, true
	case 1:
		id, err := uuid.Parse(args[0])
		if err != nil {
			fmt.Fprintf(os.Stderr, "send-test-digest: household id must be a UUID, got %q\n", args[0])
			return domain.HouseholdID{}, false
		}
		return domain.HouseholdID(id), true
	default:
		fmt.Fprintln(os.Stderr, "usage: plantation send-test-digest [household-id]")
		return domain.HouseholdID{}, false
	}
}

// signInLink prints a link that signs somebody in, and nothing else, on stdout.
// It is the way in when neither Google nor the mail server works (SPEC §19).
func signInLink(args []string, stdout io.Writer) int {
	if len(args) > 1 {
		fmt.Fprintln(os.Stderr, "usage: plantation sign-in-link [email]")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config: %v\n", err)
		return 1
	}
	if !cfg.SignIn.Enabled {
		fmt.Fprintln(os.Stderr, "sign-in-link: sign-in is off (PLANTATION_SIGN_IN_ENABLED=false)")
		return 1
	}
	address := cfg.SignIn.Operator
	if len(args) == 1 {
		address = args[0]
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	pool, err := store.Open(ctx, cfg.DatabaseURL, log)
	if err != nil {
		log.Error("database open", "err", err)
		return 1
	}
	defer pool.Close()
	if err := prepareDatabase(ctx, pool, cfg.Seeds, log); err != nil {
		log.Error("preparing database", "err", err)
		return 1
	}

	link, err := newIdentity(pool, cfg, wallClock{}).MintLink(ctx, address)
	switch {
	case errors.Is(err, identity.ErrBadEmail):
		fmt.Fprintln(os.Stderr, "sign-in-link: that is not an email address")
		return 2
	case errors.Is(err, identity.ErrNotAllowed):
		fmt.Fprintln(os.Stderr, "sign-in-link: that address has no account and no open invitation, so the link would not work")
		return 1
	case err != nil:
		log.Error("making a sign-in link", "err", err)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, link)
	return 0
}
