package web

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/BartolottiLuca/plantation/internal/store"
)

func limitedUI(t *testing.T, operator bool, created time.Time, d *fakeDrafter, ledger *fakeDrafts) http.Handler {
	t.Helper()
	_, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.Drafter, s.Drafts = d, ledger
		s.Actor = func(*http.Request) (Actor, error) {
			return Actor{Household: domain.Household{ID: hhA, CreatedAt: created, Settings: testHouseholdSettings()}, Operator: operator}, nil
		}
	})
	return mux
}

func TestADraftReservesTheMostItCanCostAndSettlesWhatItDid(t *testing.T) {
	created := testNow.AddDate(0, 0, -5)
	used := species.Usage{InputTokens: 3000, OutputTokens: 2000}
	saved := draftedResult(species.ConfidenceHigh)
	saved.Usage = used
	cost := species.Cost("gpt-6.2-sol", used)
	for name, tc := range map[string]struct {
		operator bool
		drafter  *fakeDrafter
		want     store.DraftEnd
	}{
		"saved":           {drafter: &fakeDrafter{res: saved}, want: store.DraftEnd{Drafted: true, InputTokens: 3000, OutputTokens: 2000, Cost: cost}},
		"failed":          {drafter: &fakeDrafter{res: species.Result{Usage: used}, err: species.ErrRefused}, want: store.DraftEnd{InputTokens: 3000, OutputTokens: 2000, Cost: cost}},
		"the operator's":  {operator: true, drafter: &fakeDrafter{res: saved}, want: store.DraftEnd{Drafted: true, InputTokens: 3000, OutputTokens: 2000, Cost: cost}},
		"never heard of":  {drafter: &fakeDrafter{res: species.Result{Usage: species.Usage{Unmetered: true}}, err: errors.New("timeout")}, want: store.DraftEnd{Cost: species.Most("gpt-6.2-sol")}},
		"waiting for you": {drafter: &fakeDrafter{res: draftedResult(species.ConfidenceLow)}, want: store.DraftEnd{Drafted: true}},
	} {
		t.Run(name, func(t *testing.T) {
			ledger := &fakeDrafts{}
			mux := limitedUI(t, tc.operator, created, tc.drafter, ledger)
			waitForDraft(t, mux, location(t, startDraft(t, mux, askForm())))
			if len(ledger.started) != 1 || len(ledger.finished) != 1 {
				t.Fatalf("started %d and settled %d drafts, want one of each", len(ledger.started), len(ledger.finished))
			}
			got := ledger.started[0]
			if got.Most != species.Most("gpt-6.2-sol") || got.Budget != 1_000_000 || got.Model != "gpt-6.2-sol" || !got.Now.Equal(testNow) {
				t.Errorf("reserved %+v", got)
			}
			if got.Counted == tc.operator || (got.Counted && (got.Limit != 10 || !got.Since.Equal(created))) {
				t.Errorf("counted %+v against an allowance, want ten since the household was made, and none for the operator", got)
			}
			if ledger.finished[0] != tc.want {
				t.Errorf("settled %+v, want %+v", ledger.finished[0], tc.want)
			}
		})
	}
}

func TestNoDraftStartsPastALimit(t *testing.T) {
	for name, tc := range map[string]struct {
		created  time.Time
		operator bool
		ledger   *fakeDrafts
		want     []string
	}{
		"first days": {
			created: testNow.AddDate(0, 0, -5), ledger: &fakeDrafts{used: 10, err: store.ErrAllowanceSpent},
			want: []string{"first 10 drafts", "3 a month from 11 October"},
		},
		"a later month": {
			created: testNow.AddDate(-1, 0, 0), ledger: &fakeDrafts{used: 3, err: store.ErrAllowanceSpent},
			want: []string{"used its 3 drafts", "more from 1 October"},
		},
		"the budget": {
			created: testNow, ledger: &fakeDrafts{spent: 1_000_000, err: store.ErrBudgetSpent},
			want: []string{"for everybody", "back on 1 October"},
		},
		"the budget, for the operator": {
			operator: true, ledger: &fakeDrafts{spent: 1_000_000, err: store.ErrBudgetSpent},
			want: []string{"for everybody", "back on 1 October"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDrafter{}
			mux := limitedUI(t, tc.operator, tc.created, d, tc.ledger)

			page := doGET(t, mux, "/species/new?name=wax+plant")
			assertStatus(t, page, http.StatusOK)
			assertContains(t, page, append(tc.want, "manual=1&amp;name=wax%20plant")...)
			assertNotContains(t, page, "Draft with AI", "drafts left")

			sent := startDraft(t, mux, askForm())
			assertStatus(t, sent, http.StatusTooManyRequests)
			assertContains(t, sent, tc.want...)
			if n := strings.Count(html(sent), tc.want[0]); n != 1 {
				t.Errorf("the page says why %d times", n)
			}

			no := callAPI(t, mux, nil, http.MethodPost, "/species/drafts", `{"name":"wax plant"}`).want(t, http.StatusTooManyRequests, "rate_limited")
			if msg, _ := no.body["error"].(map[string]any)["message"].(string); !strings.Contains(msg, tc.want[1]) {
				t.Errorf("message = %q", msg)
			}
			if d.callCount() != 0 {
				t.Errorf("the model was called %d times", d.callCount())
			}
		})
	}
}

func TestWhatIsLeftIsShown(t *testing.T) {
	created := testNow.AddDate(0, 0, -5)
	mux := limitedUI(t, false, created, &fakeDrafter{}, &fakeDrafts{used: 4})
	assertContains(t, doGET(t, mux, "/species/new"), "6 of 10 drafts left until 11 October", "Draft with AI")
	got := callAPI(t, mux, nil, http.MethodGet, "/drafting", "").want(t, http.StatusOK, "").body
	if got["enabled"] != true || got["available"] != true || got["limit"] != 10.0 || got["left"] != 6.0 || got["renews_at"] != "2026-10-11T12:00:00Z" {
		t.Errorf("drafting = %v", got)
	}

	mux = limitedUI(t, true, created, &fakeDrafter{}, &fakeDrafts{used: 40})
	assertNotContains(t, doGET(t, mux, "/species/new"), "drafts left")
	got = callAPI(t, mux, nil, http.MethodGet, "/drafting", "").want(t, http.StatusOK, "").body
	if got["available"] != true || got["limit"] != nil || got["renews_at"] != nil {
		t.Errorf("the operator's drafting = %v", got)
	}

	_, _, mux2 := testUI(t, nil)
	if got := callAPI(t, mux2, nil, http.MethodGet, "/drafting", "").want(t, http.StatusOK, "").body; got["enabled"] != false || got["available"] != false {
		t.Errorf("drafting while it is off = %v", got)
	}
}
