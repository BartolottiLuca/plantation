package main

import (
	"testing"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

func TestParseHouseholdArg(t *testing.T) {
	other := uuid.MustParse("8f14e45f-ceea-467f-a9b6-1c4c1b4f0e2a")
	tests := []struct {
		name   string
		args   []string
		want   domain.HouseholdID
		wantOK bool
	}{
		{"no argument is the default household", nil, domain.DefaultHouseholdID, true},
		{"a uuid names that household", []string{other.String()}, domain.HouseholdID(other), true},
		{"not a uuid is a usage error", []string{"home"}, domain.HouseholdID{}, false},
		{"two arguments is a usage error", []string{other.String(), "x"}, domain.HouseholdID{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parseHouseholdArg(tt.args)
			if ok != tt.wantOK || got != tt.want {
				t.Fatalf("parseHouseholdArg(%q) = %s, %v; want %s, %v", tt.args, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestSendTestDigestUsageErrorExitsTwo(t *testing.T) {
	t.Setenv("PLANTATION_DATABASE_URL", "")
	if code := run([]string{"send-test-digest", "not-a-uuid"}); code != 2 {
		t.Fatalf("exit code = %d, want 2", code)
	}
}
