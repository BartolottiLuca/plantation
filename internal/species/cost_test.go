package species

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/openai/openai-go/v3/option"

	"github.com/BartolottiLuca/plantation/internal/care"
)

func TestADraftSaysWhatItUsedHoweverItEnds(t *testing.T) {
	one := Usage{InputTokens: 3120, OutputTokens: 1874}
	for name, tc := range map[string]struct {
		replies []reply
		want    Usage
		fails   bool
	}{
		"clean":             {replies: []reply{message(t, fixture(t), "completed")}, want: one},
		"corrected":         {replies: []reply{message(t, withKc(t, 9), "completed"), message(t, fixture(t), "completed")}, want: Usage{InputTokens: 6240, OutputTokens: 3748}},
		"correction failed": {replies: []reply{message(t, withKc(t, 9), "completed"), apiError(500, "server_error", "")}, want: one},
		"refused":           {replies: []reply{messageText(t, "", "refusal")}, want: one, fails: true},
		"cut off":           {replies: []reply{messageText(t, "{", "max_output_tokens")}, want: one, fails: true},
		"rate limited":      {replies: []reply{apiError(429, "requests", "rate_limit_exceeded")}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := newHarness(t, tc.replies...).drafter.Draft(context.Background(), goodRequest())
			if (err != nil) != tc.fails || res.Usage != tc.want || res.Model != DefaultModel {
				t.Errorf("used %+v on %q, err %v; want %+v", res.Usage, res.Model, err, tc.want)
			}
		})
	}
}

func TestAnAnswerNobodyHeardIsUnmetered(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls > 1 {
			answer := message(t, fixture(t), "completed")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(answer.body)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := NewOpenAIDrafter(testKey, "", &care.NoopClock{Instant: draftedAt}, log, option.WithBaseURL(srv.URL), option.WithMaxRetries(1))
	res, err := d.Draft(context.Background(), goodRequest())
	if err != nil || calls != 2 || !res.Usage.Unmetered {
		t.Errorf("after %d calls: %+v, %v; want the lost first one noticed", calls, res.Usage, err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = listener.Close()
	d = NewOpenAIDrafter(testKey, "", &care.NoopClock{Instant: draftedAt}, log,
		option.WithBaseURL("http://"+listener.Addr().String()), option.WithMaxRetries(0))
	if res, err := d.Draft(context.Background(), goodRequest()); err == nil || res.Usage != (Usage{}) {
		t.Errorf("a request that never left used %+v, %v", res.Usage, err)
	}
}

func TestCostIsTheListPriceAndNeverAboveTheMost(t *testing.T) {
	u := Usage{InputTokens: 1000, OutputTokens: 2000}
	for model, want := range map[string]int64{
		"gpt-6-astra": 110_000, "gpt-6.3-astra": 88_000, "gpt-6.2-sol": 22_000, "somebody-elses": 110_000,
	} {
		if got := Cost(model, u); got != want {
			t.Errorf("%s = %d, want %d", model, got, want)
		}
		if got := Cost(model, Usage{Unmetered: true}); got != Most(model) {
			t.Errorf("%s unmetered = %d, want the most, %d", model, got, Most(model))
		}
	}
	if !Priced(DefaultModel) || Priced("somebody-elses") {
		t.Error("the default model must have a price, and an unknown one none")
	}
}

// A token is at least a byte, so bytes bound what the longest request can use.
func TestTheLongestDraftFitsInWhatIsReserved(t *testing.T) {
	schema, err := json.Marshal(outputSchema())
	if err != nil {
		t.Fatal(err)
	}
	longest := userMessage(Request{
		Name: strings.Repeat("&", maxNameLen), LabelText: strings.Repeat("&", maxLabelLen), Notes: strings.Repeat("&", maxNotesLen),
	})
	const framing = 1000
	call := len(systemPrompt) + len(schema) + len(longest) + framing
	const correction = 5000
	if most := call + (call + maxOutputTokens + correction); most > mostInputTokens {
		t.Errorf("a draft can send %d tokens, more than the %d reserved", most, mostInputTokens)
	}
}

func TestAllowance(t *testing.T) {
	kiritimati, err := time.LoadLocation("Pacific/Kiritimati")
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, time.January, 10, 9, 0, 0, 0, time.UTC)
	first := time.Date(2026, time.February, 9, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		now  time.Time
		zone *time.Location
		want Allowance
	}{
		"new":                       {created, time.UTC, Allowance{Limit: 10, Since: created, Until: first, First: true}},
		"last moment of 30 days":    {first.Add(-1), time.UTC, Allowance{Limit: 10, Since: created, Until: first, First: true}},
		"the rest of that month":    {first, time.UTC, Allowance{Limit: 3, Since: first, Until: time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)}},
		"a later month":             {time.Date(2026, time.December, 31, 23, 0, 0, 0, time.UTC), time.UTC, Allowance{Limit: 3, Since: time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC), Until: time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)}},
		"the household's own month": {time.Date(2026, time.March, 31, 12, 0, 0, 0, time.UTC), kiritimati, Allowance{Limit: 3, Since: time.Date(2026, time.April, 1, 0, 0, 0, 0, kiritimati), Until: time.Date(2026, time.May, 1, 0, 0, 0, 0, kiritimati)}},
	} {
		got := AllowanceAt(created, tc.now, tc.zone)
		if got.Limit != tc.want.Limit || got.First != tc.want.First || !got.Since.Equal(tc.want.Since) || !got.Until.Equal(tc.want.Until) {
			t.Errorf("%s = %+v, want %+v", name, got, tc.want)
		}
	}
}
