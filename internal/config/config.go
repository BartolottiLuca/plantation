// Package config parses environment variables into a typed Config, validated at boot.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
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
	LogLevel    slog.Level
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

	return cfg, nil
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
