package config

import (
	"reflect"
	"strings"
	"testing"
)

func setRequired(t *testing.T) {
	t.Helper()
	t.Setenv("PLANTATION_DATABASE_URL", "postgres://plantation:plantation@localhost:5432/plantation")
	for _, seed := range []string{
		"PLANTATION_TZ", "PLANTATION_DIGEST_HOUR", "PLANTATION_LATITUDE", "PLANTATION_LONGITUDE", "PLANTATION_DISCORD_WEBHOOK_URL",
	} {
		t.Setenv(seed, "")
	}
	t.Setenv("PLANTATION_BASE_URL", "http://localhost:8080")
}

func TestLoadMinimalBoot(t *testing.T) {
	setRequired(t)
	t.Setenv("PLANTATION_HTTP_ADDR", "")
	t.Setenv("PLANTATION_LOG_LEVEL", "")
	t.Setenv("PLANTATION_WEATHER_ENABLED", "")
	t.Setenv("PLANTATION_TADO_ENABLED", "")
	t.Setenv("PLANTATION_DISCORD_ENABLED", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("minimal boot: %v", err)
	}
	if cfg.HTTPAddr != ":8080" {
		t.Fatalf("HTTPAddr = %q, want :8080", cfg.HTTPAddr)
	}
	if !cfg.WeatherEnabled || !cfg.TadoEnabled || !cfg.DiscordEnabled {
		t.Fatalf("weather, tado, discord = %v, %v, %v; all default to on", cfg.WeatherEnabled, cfg.TadoEnabled, cfg.DiscordEnabled)
	}
	if want := (Seeds{DigestHour: 9}); !reflect.DeepEqual(cfg.Seeds, want) {
		t.Fatalf("Seeds = %+v, want %+v", cfg.Seeds, want)
	}
}

func TestLoadSeeds(t *testing.T) {
	setRequired(t)
	t.Setenv("PLANTATION_TZ", "Europe/London")
	t.Setenv("PLANTATION_DIGEST_HOUR", "0")
	t.Setenv("PLANTATION_LATITUDE", "0")
	t.Setenv("PLANTATION_LONGITUDE", "-0.1")
	t.Setenv("PLANTATION_DISCORD_WEBHOOK_URL", " https://discord.com/api/webhooks/1/x\n")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	s := cfg.Seeds
	if s.Zone == nil || s.Zone.String() != "Europe/London" || s.DigestHour != 0 {
		t.Errorf("zone, hour = %v, %d", s.Zone, s.DigestHour)
	}
	if s.Latitude == nil || *s.Latitude != 0 || s.Longitude == nil || *s.Longitude != -0.1 {
		t.Error("the coordinates were not read; a latitude of 0 is a latitude")
	}
	if s.DiscordWebhook != "https://discord.com/api/webhooks/1/x" {
		t.Error("the webhook was not trimmed")
	}
	if len(s.Set) != 5 {
		t.Errorf("Set = %v, want all five names", s.Set)
	}
}

func TestLoadNeverQuotesACoordinate(t *testing.T) {
	for _, bad := range []string{"123.456", "12,3456", "NaN"} {
		setRequired(t)
		t.Setenv("PLANTATION_LATITUDE", bad)
		t.Setenv("PLANTATION_LONGITUDE", "1")
		_, err := Load()
		if err == nil || strings.Contains(err.Error(), bad) {
			t.Errorf("latitude %q: err = %v, want an error without the value", bad, err)
		}
	}
}

func TestLoadRejects(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantSub string
	}{
		{
			name:    "missing database url",
			env:     map[string]string{"PLANTATION_DATABASE_URL": ""},
			wantSub: "PLANTATION_DATABASE_URL",
		},
		{
			name:    "the machine's timezone",
			env:     map[string]string{"PLANTATION_TZ": "Local"},
			wantSub: "PLANTATION_TZ",
		},
		{
			name:    "invalid timezone",
			env:     map[string]string{"PLANTATION_TZ": "Not/A/Zone"},
			wantSub: "PLANTATION_TZ",
		},
		{
			name:    "missing base url",
			env:     map[string]string{"PLANTATION_BASE_URL": ""},
			wantSub: "PLANTATION_BASE_URL",
		},
		{
			name:    "relative base url",
			env:     map[string]string{"PLANTATION_BASE_URL": "/plants"},
			wantSub: "PLANTATION_BASE_URL",
		},
		{
			name:    "digest hour too high",
			env:     map[string]string{"PLANTATION_DIGEST_HOUR": "24"},
			wantSub: "PLANTATION_DIGEST_HOUR",
		},
		{
			name:    "digest hour negative",
			env:     map[string]string{"PLANTATION_DIGEST_HOUR": "-1"},
			wantSub: "PLANTATION_DIGEST_HOUR",
		},
		{
			name:    "digest hour not a number",
			env:     map[string]string{"PLANTATION_DIGEST_HOUR": "nine"},
			wantSub: "PLANTATION_DIGEST_HOUR",
		},
		{
			name:    "bad log level",
			env:     map[string]string{"PLANTATION_LOG_LEVEL": "trace"},
			wantSub: "PLANTATION_LOG_LEVEL",
		},
		{
			name:    "latitude alone",
			env:     map[string]string{"PLANTATION_LATITUDE": "51.5"},
			wantSub: "PLANTATION_LONGITUDE",
		},
		{
			name:    "longitude alone, with weather off",
			env:     map[string]string{"PLANTATION_LONGITUDE": "1", "PLANTATION_WEATHER_ENABLED": "false"},
			wantSub: "PLANTATION_LATITUDE",
		},
		{
			name:    "latitude out of range",
			env:     map[string]string{"PLANTATION_LATITUDE": "100"},
			wantSub: "PLANTATION_LATITUDE",
		},
		{
			name:    "bad weather flag",
			env:     map[string]string{"PLANTATION_WEATHER_ENABLED": "maybe"},
			wantSub: "PLANTATION_WEATHER_ENABLED",
		},
		{
			name:    "bad tado flag",
			env:     map[string]string{"PLANTATION_TADO_ENABLED": "maybe"},
			wantSub: "PLANTATION_TADO_ENABLED",
		},
		{
			name:    "bad discord flag",
			env:     map[string]string{"PLANTATION_DISCORD_ENABLED": "maybe"},
			wantSub: "PLANTATION_DISCORD_ENABLED",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setRequired(t)
			for k, v := range tt.env {
				t.Setenv(k, v)
			}
			_, err := Load()
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.wantSub) {
				t.Fatalf("error %q does not name %q", err, tt.wantSub)
			}
		})
	}
}

func TestLoadOpenAIIsOptional(t *testing.T) {
	setRequired(t)
	t.Setenv("PLANTATION_OPENAI_API_KEY", "")
	t.Setenv("PLANTATION_OPENAI_MODEL", "")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("a boot without a key must work: %v", err)
	}
	if cfg.OpenAIAPIKey != "" || cfg.OpenAIModel != "" {
		t.Fatalf("got key/model %q/%q, want both empty", cfg.OpenAIAPIKey, cfg.OpenAIModel)
	}
}

func TestLoadOpenAIKeyAndModel(t *testing.T) {
	setRequired(t)
	t.Setenv("PLANTATION_OPENAI_API_KEY", "  sk-test-key\n")
	t.Setenv("PLANTATION_OPENAI_MODEL", "gpt-6.1-sol")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.OpenAIAPIKey != "sk-test-key" {
		t.Fatalf("key = %q, want it trimmed (a sealed secret often ends in a newline)", cfg.OpenAIAPIKey)
	}
	if cfg.OpenAIModel != "gpt-6.1-sol" {
		t.Fatalf("model = %q", cfg.OpenAIModel)
	}
}

func TestLoadRejectsAMangledModelWithoutEchoingTheKey(t *testing.T) {
	for _, bad := range []string{"gpt 6 astra", `"gpt-6-astra"`, "-gpt", "gpt;rm"} {
		setRequired(t)
		t.Setenv("PLANTATION_OPENAI_API_KEY", "sk-must-not-leak")
		t.Setenv("PLANTATION_OPENAI_MODEL", bad)

		_, err := Load()
		if err == nil {
			t.Fatalf("model %q accepted", bad)
		}
		if !strings.Contains(err.Error(), "PLANTATION_OPENAI_MODEL") {
			t.Errorf("model %q: error %q does not name the variable", bad, err)
		}
		if strings.Contains(err.Error(), "sk-must-not-leak") {
			t.Errorf("error leaks the API key: %q", err)
		}
	}
}
