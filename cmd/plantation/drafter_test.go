package main

import (
	"log/slog"
	"testing"

	"github.com/BartolottiLuca/plantation/internal/config"
	"github.com/BartolottiLuca/plantation/internal/species"
)

func TestDraftingIsOffWithoutAKeyOrTheBudgetForOneDraft(t *testing.T) {
	most := species.Most(species.DefaultModel)
	for name, tc := range map[string]struct {
		key    string
		budget int64
		on     bool
	}{
		"no key":            {budget: most},
		"no budget":         {key: "k"},
		"not enough budget": {key: "k", budget: most - 1},
		"just enough":       {key: "k", budget: most, on: true},
	} {
		got := newDrafter(config.Config{OpenAIAPIKey: tc.key, DraftBudgetMicros: tc.budget}, wallClock{}, slog.New(slog.DiscardHandler))
		if _, off := got.(species.NoopDrafter); off == tc.on {
			t.Errorf("%s: drafting on = %v, want %v", name, !off, tc.on)
		}
	}
}
