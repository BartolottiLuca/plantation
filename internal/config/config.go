// Package config parses environment variables into a typed Config, validated at boot.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/identity"
)

type Config struct {
	DatabaseURL string
	HTTPAddr    string
	BaseURL     string
	// Seeds are not settings: outside the import at first boot, read the household's own.
	Seeds          Seeds
	WeatherEnabled bool
	TadoEnabled    bool
	DiscordEnabled bool
	WriteToken     string
	// OpenAIAPIKey enables species drafting; empty leaves it disabled. Never logged.
	OpenAIAPIKey string
	// OpenAIModel overrides the drafter's default model; empty means the default.
	OpenAIModel string
	// DraftBudgetMicros is what drafting may cost in a month, in millionths of a dollar.
	DraftBudgetMicros int64
	LogLevel          slog.Level
	SignIn            SignIn
}

// SignIn is SPEC §19. While it is not Enabled the rest may be incomplete.
type SignIn struct {
	Enabled bool
	// Operator is as identity.ParseEmail returns it. Never logged.
	Operator   string
	SignUpOpen bool
	// GoogleClientID and GoogleClientSecret are both set or both empty. The secret
	// is never logged.
	GoogleClientID, GoogleClientSecret string
	SMTP                               SMTP
}

// SMTP is unset when Host is empty.
type SMTP struct {
	Host string
	Port int
	// Username and Password are both set or both empty. The password is never logged.
	Username, Password string
	From               string
}

// Seeds give the default household its settings when it has none yet (SPEC §18).
type Seeds struct {
	Zone       *time.Location // nil when unset
	DigestHour int
	// Latitude and Longitude are both set or both nil. Never logged.
	Latitude, Longitude *float64
	// DiscordWebhook is unchecked: cmd passes it through notify.ParseWebhook. Never logged.
	DiscordWebhook string
	// Set names the variables that were given, for logging without their values.
	Set []string
}

const maxDraftBudgetUSD = 10_000

func Load() (Config, error) {
	var cfg Config
	var err error

	cfg.DatabaseURL, err = require("PLANTATION_DATABASE_URL")
	if err != nil {
		return Config{}, err
	}
	cfg.BaseURL, err = require("PLANTATION_BASE_URL")
	if err != nil {
		return Config{}, err
	}
	if err := validateBaseURL(cfg.BaseURL); err != nil {
		return Config{}, err
	}

	cfg.HTTPAddr = envOr("PLANTATION_HTTP_ADDR", ":8080")

	cfg.Seeds, err = loadSeeds()
	if err != nil {
		return Config{}, err
	}

	cfg.LogLevel, err = parseLogLevel(envOr("PLANTATION_LOG_LEVEL", "info"))
	if err != nil {
		return Config{}, err
	}

	cfg.WriteToken = strings.TrimSpace(os.Getenv("PLANTATION_WRITE_TOKEN"))
	cfg.OpenAIAPIKey = strings.TrimSpace(os.Getenv("PLANTATION_OPENAI_API_KEY"))

	cfg.OpenAIModel = strings.TrimSpace(os.Getenv("PLANTATION_OPENAI_MODEL"))
	if cfg.OpenAIModel != "" && !modelID.MatchString(cfg.OpenAIModel) {
		return Config{}, fmt.Errorf("PLANTATION_OPENAI_MODEL %q is not a model id", cfg.OpenAIModel)
	}

	budget := envOr("PLANTATION_DRAFT_BUDGET_USD", "25")
	dollars, err := strconv.ParseFloat(budget, 64)
	if err != nil || !(dollars >= 0 && dollars <= maxDraftBudgetUSD) {
		return Config{}, fmt.Errorf("PLANTATION_DRAFT_BUDGET_USD %q is not from 0 to %d", budget, maxDraftBudgetUSD)
	}
	cfg.DraftBudgetMicros = int64(math.Round(dollars * 1e6))

	cfg.TadoEnabled, err = envBool("PLANTATION_TADO_ENABLED", true)
	if err != nil {
		return Config{}, err
	}

	cfg.WeatherEnabled, err = envBool("PLANTATION_WEATHER_ENABLED", true)
	if err != nil {
		return Config{}, err
	}
	cfg.DiscordEnabled, err = envBool("PLANTATION_DISCORD_ENABLED", true)
	if err != nil {
		return Config{}, err
	}

	cfg.SignIn, err = loadSignIn()
	if err != nil {
		return Config{}, err
	}
	if cfg.SignIn.Enabled {
		if err := cfg.checkSignIn(); err != nil {
			return Config{}, err
		}
	}
	return cfg, nil
}

// loadSignIn refuses only what could never be right, so that an unfinished setup
// cannot stop an app whose sign-in is still off (SPEC §12).
func loadSignIn() (SignIn, error) {
	var s SignIn
	var err error
	if s.Enabled, err = envBool("PLANTATION_SIGN_IN_ENABLED", false); err != nil {
		return SignIn{}, err
	}
	if s.SignUpOpen, err = envBool("PLANTATION_SIGN_UP_OPEN", false); err != nil {
		return SignIn{}, err
	}
	if s.Operator, err = envEmail("PLANTATION_OPERATOR_EMAIL"); err != nil {
		return SignIn{}, err
	}
	s.GoogleClientID = strings.TrimSpace(os.Getenv("PLANTATION_GOOGLE_CLIENT_ID"))
	s.GoogleClientSecret = strings.TrimSpace(os.Getenv("PLANTATION_GOOGLE_CLIENT_SECRET"))

	s.SMTP.Host = strings.TrimSpace(os.Getenv("PLANTATION_SMTP_HOST"))
	if h := s.SMTP.Host; h != "" && !hostname.MatchString(h) && net.ParseIP(h) == nil {
		return SignIn{}, errors.New("PLANTATION_SMTP_HOST must be a host name alone, with no scheme and no port")
	}
	if s.SMTP.Port, err = envInt("PLANTATION_SMTP_PORT", 587, 1, 65535); err != nil {
		return SignIn{}, err
	}
	s.SMTP.Username = strings.TrimSpace(os.Getenv("PLANTATION_SMTP_USERNAME"))
	s.SMTP.Password = strings.TrimSpace(os.Getenv("PLANTATION_SMTP_PASSWORD"))
	if s.SMTP.From, err = envEmail("PLANTATION_SMTP_FROM"); err != nil {
		return SignIn{}, err
	}
	return s, nil
}

// checkSignIn is what sign-in requires once it is on.
func (cfg Config) checkSignIn() error {
	s := cfg.SignIn
	needs := func(missing, because string) error {
		return fmt.Errorf("%s is required when %s", missing, because)
	}
	switch m := s.SMTP; {
	case s.Operator == "":
		return needs("PLANTATION_OPERATOR_EMAIL", "PLANTATION_SIGN_IN_ENABLED is true")
	case s.GoogleClientID == "" && s.GoogleClientSecret != "":
		return needs("PLANTATION_GOOGLE_CLIENT_ID", "PLANTATION_GOOGLE_CLIENT_SECRET is set")
	case s.GoogleClientID != "" && s.GoogleClientSecret == "":
		return needs("PLANTATION_GOOGLE_CLIENT_SECRET", "PLANTATION_GOOGLE_CLIENT_ID is set")
	case m.Host == "" && (m.Username != "" || m.Password != "" || m.From != ""):
		return needs("PLANTATION_SMTP_HOST", "another PLANTATION_SMTP_ variable is set")
	case m.Host != "" && m.From == "":
		return needs("PLANTATION_SMTP_FROM", "PLANTATION_SMTP_HOST is set")
	case m.Username == "" && m.Password != "":
		return needs("PLANTATION_SMTP_USERNAME", "PLANTATION_SMTP_PASSWORD is set")
	case m.Username != "" && m.Password == "":
		return needs("PLANTATION_SMTP_PASSWORD", "PLANTATION_SMTP_USERNAME is set")
	case m.Host == "" && s.GoogleClientID == "":
		return errors.New("PLANTATION_SIGN_IN_ENABLED is true but there is no way to sign in: set PLANTATION_SMTP_HOST or PLANTATION_GOOGLE_CLIENT_ID")
	case cfg.WriteToken != "":
		return errors.New("PLANTATION_WRITE_TOKEN cannot be set when PLANTATION_SIGN_IN_ENABLED is true: a browser cannot send it")
	}
	u, err := url.Parse(cfg.BaseURL)
	if err != nil || (u.Scheme != "https" && (u.Scheme != "http" || !isLocalhost(u.Hostname()))) {
		return errors.New("PLANTATION_BASE_URL must be https when PLANTATION_SIGN_IN_ENABLED is true, except on localhost")
	}
	return nil
}

func isLocalhost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

var hostname = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

// envEmail returns "" when key is unset. Its error leaves the value out: it is
// how to reach somebody.
func envEmail(key string) (string, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return "", nil
	}
	email, err := identity.ParseEmail(raw)
	if err != nil {
		return "", fmt.Errorf("%s must be one bare email address", key)
	}
	return email, nil
}

func loadSeeds() (Seeds, error) {
	var s Seeds
	var err error
	if name := strings.TrimSpace(os.Getenv("PLANTATION_TZ")); name != "" {
		s.Zone, err = time.LoadLocation(name)
		if err != nil || name == "Local" {
			return Seeds{}, fmt.Errorf("PLANTATION_TZ is not a valid IANA timezone: %q", name)
		}
	}
	s.DigestHour, err = envInt("PLANTATION_DIGEST_HOUR", 9, 0, 23)
	if err != nil {
		return Seeds{}, err
	}
	s.Latitude, err = envDegrees("PLANTATION_LATITUDE", 90)
	if err != nil {
		return Seeds{}, err
	}
	s.Longitude, err = envDegrees("PLANTATION_LONGITUDE", 180)
	if err != nil {
		return Seeds{}, err
	}
	switch {
	case s.Latitude == nil && s.Longitude != nil:
		return Seeds{}, errors.New("PLANTATION_LONGITUDE is set but PLANTATION_LATITUDE is not")
	case s.Latitude != nil && s.Longitude == nil:
		return Seeds{}, errors.New("PLANTATION_LATITUDE is set but PLANTATION_LONGITUDE is not")
	}
	s.DiscordWebhook = strings.TrimSpace(os.Getenv("PLANTATION_DISCORD_WEBHOOK_URL"))

	for _, key := range []string{
		"PLANTATION_TZ", "PLANTATION_DIGEST_HOUR", "PLANTATION_LATITUDE", "PLANTATION_LONGITUDE", "PLANTATION_DISCORD_WEBHOOK_URL",
	} {
		if strings.TrimSpace(os.Getenv(key)) != "" {
			s.Set = append(s.Set, key)
		}
	}
	return s, nil
}

// modelID accepts model id shapes (letters, digits, dots, hyphens, colons,
// slashes — fine-tuned ids contain colons) and refuses whitespace and quotes,
// which only ever mean a mangled value in a manifest.
var modelID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*$`)

func require(key string) (string, error) {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return "", fmt.Errorf("%s is required", key)
	}
	return v, nil
}

func envOr(key, fallback string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	return v
}

func envInt(key string, fallback, lo, hi int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("%s must be an integer %d–%d, got %q", key, lo, hi, raw)
	}
	return n, nil
}

func envBool(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	switch strings.ToLower(raw) {
	case "":
		return fallback, nil
	case "true", "1", "yes":
		return true, nil
	case "false", "0", "no":
		return false, nil
	default:
		return false, fmt.Errorf("%s must be true or false, got %q", key, raw)
	}
}

// envDegrees returns nil when key is unset. Its errors leave the value out: it
// is where someone lives.
func envDegrees(key string, limit float64) (*float64, error) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return nil, nil
	}
	f, err := strconv.ParseFloat(raw, 64)
	// Written this way round so NaN, which ParseFloat accepts, is refused.
	if err != nil || !(f >= -limit && f <= limit) {
		return nil, fmt.Errorf("%s must be a number between -%v and %v", key, limit, limit)
	}
	return &f, nil
}

func parseLogLevel(raw string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("PLANTATION_LOG_LEVEL must be debug|info|warn|error, got %q", raw)
	}
}

func validateBaseURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("PLANTATION_BASE_URL must be an absolute URL, got %q", raw)
	}
	return nil
}
