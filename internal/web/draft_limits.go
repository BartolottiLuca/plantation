package web

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// draftsLeft is what stands between somebody and another draft (SPEC §16).
type draftsLeft struct {
	// Allowance is nil for the operator, who has none.
	Allowance *species.Allowance
	Left      int  // of the allowance
	OverSpent bool // the deployment's budget has no room for another
	NextMonth time.Time
}

func (l draftsLeft) allowanceSpent() bool { return l.Allowance != nil && l.Left == 0 }

func (l draftsLeft) blocked() bool { return l.OverSpent || l.allowanceSpent() }

// moreAt is when there will be more, or nil when nothing runs out.
func (l draftsLeft) moreAt() *time.Time {
	var at time.Time
	if l.Allowance != nil {
		at = l.Allowance.Until
	}
	if l.OverSpent && (!l.allowanceSpent() || l.NextMonth.After(at)) {
		at = l.NextMonth
	}
	if at.IsZero() {
		return nil
	}
	return &at
}

func (s *Server) allowance(a Actor, now time.Time) *species.Allowance {
	if a.Operator {
		return nil
	}
	out := species.AllowanceAt(a.Household.CreatedAt, now, a.Household.Settings.Zone)
	return &out
}

func nextMonth(now time.Time) time.Time {
	y, m, _ := now.UTC().Date()
	return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
}

func (s *Server) draftsLeft(ctx context.Context, a Actor) (draftsLeft, error) {
	now := s.Clock.Now()
	out := draftsLeft{Allowance: s.allowance(a, now), NextMonth: nextMonth(now)}
	if out.Allowance != nil {
		used, err := s.Drafts.Count(ctx, a.Household.ID, out.Allowance.Since, now)
		if err != nil {
			return out, err
		}
		out.Left = max(0, out.Allowance.Limit-used)
	}
	spent, err := s.Drafts.Spent(ctx, now)
	if err != nil {
		return out, err
	}
	out.OverSpent = spent+species.Most(s.Drafter.Model()) > s.DraftBudgetMicros
	return out, nil
}

// reserveDraft takes a draft from the household's allowance and the most it can
// cost from the budget, or is a refusal that says why it cannot.
func (s *Server) reserveDraft(ctx context.Context, a Actor, now time.Time) (uuid.UUID, error) {
	model := s.Drafter.Model()
	d := store.NewDraft{Now: now, Model: model, Most: species.Most(model), Budget: s.DraftBudgetMicros}
	allowance := s.allowance(a, now)
	if allowance != nil {
		d.Counted, d.Limit, d.Since = true, allowance.Limit, allowance.Since
	}
	id, err := s.Drafts.Start(ctx, a.Household.ID, d)
	left := draftsLeft{Allowance: allowance, NextMonth: nextMonth(now)}
	switch {
	case errors.Is(err, store.ErrAllowanceSpent):
	case errors.Is(err, store.ErrBudgetSpent):
		left.OverSpent, left.Left = true, 1
	default:
		return id, err
	}
	return id, &refusal{Code: codeRateLimited, Message: a.whyNoDraft(left)}
}

func (a Actor) whyNoDraft(l draftsLeft) string {
	more := l.moreAt().In(a.Household.Settings.Zone).Format("2 January")
	switch {
	case !l.allowanceSpent():
		return "Drafting has used up its budget for this month, for everybody. It is back on " + more + ". Until then, fill the species in by hand."
	case l.Allowance.First:
		return fmt.Sprintf("Your household has used its first %d drafts. It has %d a month from %s. Until then, fill the species in by hand.",
			l.Allowance.Limit, species.MonthlyDrafts(), more)
	default:
		return fmt.Sprintf("Your household has used its %d drafts for now. It has more from %s. Until then, fill the species in by hand.",
			l.Allowance.Limit, more)
	}
}

// settleDraft records what a draft used in place of what was reserved for it. If
// it cannot, the reservation stands, which errs on the side of spending less.
func (s *Server) settleDraft(a Actor, id uuid.UUID, out draftOutcome) {
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	used := out.Result.Usage
	err := s.Drafts.Finish(ctx, a.Household.ID, id, store.DraftEnd{
		Drafted: out.State != draftFailed, InputTokens: used.InputTokens, OutputTokens: used.OutputTokens,
		Cost: species.Cost(s.Drafter.Model(), used),
	})
	if err != nil {
		slog.Error("recording what a draft used", "household_id", a.Household.ID.String(), "err", err)
	}
}

type apiDrafting struct {
	Enabled   bool       `json:"enabled" doc:"Whether this deployment has drafting at all."`
	Available bool       `json:"available" doc:"Whether a draft could start now, but for the hourly limit."`
	Limit     *int       `json:"limit" doc:"How many the household has until renews_at. Null when it has no limit of its own."`
	Left      *int       `json:"left" doc:"How many of them are left."`
	RenewsAt  *time.Time `json:"renews_at" doc:"When there will be more. Null when nothing runs out."`
}

func (s *Server) apiDrafting(c *apiCall, _ nothing) (apiDrafting, error) {
	if !s.draftingEnabled() {
		return apiDrafting{}, nil
	}
	left, err := s.draftsLeft(c.Context(), c.Actor)
	if err != nil {
		return apiDrafting{}, fmt.Errorf("reading what is left for drafts: %w", err)
	}
	out := apiDrafting{Enabled: true, Available: !left.blocked(), RenewsAt: left.moreAt()}
	if left.Allowance != nil {
		out.Limit, out.Left = &left.Allowance.Limit, &left.Left
	}
	return out, nil
}
