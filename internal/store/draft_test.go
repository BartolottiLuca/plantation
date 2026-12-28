package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestDraftsStopAtTheAllowanceAndFailedOnesAreGivenBack(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewDraftRepo(pool)
	now := time.Date(2026, time.March, 20, 10, 0, 0, 0, time.UTC)
	draft := NewDraft{Now: now, Model: "m", Most: 5, Budget: 1000, Counted: true, Limit: 2, Since: now.AddDate(0, 0, -10)}
	start := func(d NewDraft) uuid.UUID {
		t.Helper()
		id, err := repo.Start(ctx, home, d)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	finish := func(id uuid.UUID, end DraftEnd) {
		t.Helper()
		if err := repo.Finish(ctx, home, id, end); err != nil {
			t.Fatal(err)
		}
	}
	used := func(want int, why string) {
		t.Helper()
		if n, err := repo.Count(ctx, home, draft.Since, draft.Now); err != nil || n != want {
			t.Errorf("Count = %d, %v; want %d: %s", n, err, want, why)
		}
	}

	earlier := draft
	earlier.Now = draft.Since.Add(-time.Second)
	finish(start(earlier), DraftEnd{Drafted: true})
	operators := draft
	operators.Counted = false
	finish(start(operators), DraftEnd{Drafted: true})
	used(0, "one was before the allowance began and one is the operator's")

	first, second := start(draft), start(draft)
	used(2, "a draft that is running counts")
	if _, err := repo.Start(ctx, home, draft); !errors.Is(err, ErrAllowanceSpent) {
		t.Fatalf("a third of two = %v, want ErrAllowanceSpent", err)
	}
	start(operators)
	finish(first, DraftEnd{Drafted: true, Cost: 1})
	finish(second, DraftEnd{Cost: 1})
	used(1, "the failed one is given back")
	start(draft)
	used(2, "")

	draft.Now = now.Add(draftGivenUp)
	used(1, "one that never ended is given back in the end")
}

func TestDraftsTogetherStayWithinTheMonthsBudget(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewDraftRepo(pool)
	other := mustHousehold(t, NewHouseholdRepo(pool), "Other")
	now := time.Date(2026, time.March, 31, 23, 59, 0, 0, time.UTC)
	draft := NewDraft{Now: now, Model: "m", Most: 10, Budget: 45}
	spent := func(at time.Time, want int64) {
		t.Helper()
		if got, err := repo.Spent(ctx, at); err != nil || got != want {
			t.Errorf("Spent = %d, %v; want %d", got, err, want)
		}
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	begun := 0
	for i := range 16 {
		hh := home
		if i%2 == 0 {
			hh = other
		}
		wg.Go(func() {
			_, err := repo.Start(ctx, hh, draft)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				begun++
			} else if !errors.Is(err, ErrBudgetSpent) {
				t.Errorf("Start = %v", err)
			}
		})
	}
	wg.Wait()
	if begun != 4 {
		t.Fatalf("%d drafts of 10 began within 45, want 4", begun)
	}
	spent(now, 40)

	mine, err := repo.Start(ctx, home, NewDraft{Now: now, Model: "m", Most: 5, Budget: 45})
	if err != nil {
		t.Fatalf("what is left exactly: %v", err)
	}
	if err := repo.Finish(ctx, home, mine, DraftEnd{Drafted: true, InputTokens: 7, OutputTokens: 9, Cost: 2}); err != nil {
		t.Fatal(err)
	}
	spent(now, 42)
	// The 1st of the month, UTC. What is spent stays in the month it began in.
	spent(now.Add(time.Minute), 0)
	draft.Now = now.Add(time.Minute)
	if _, err := repo.Start(ctx, home, draft); err != nil {
		t.Errorf("a new month: %v", err)
	}
	draft.Budget = 0
	if _, err := repo.Start(ctx, home, draft); !errors.Is(err, ErrBudgetSpent) {
		t.Errorf("a budget of nothing = %v, want ErrBudgetSpent", err)
	}
}
