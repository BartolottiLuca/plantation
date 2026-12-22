package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
)

const digestKey = "digest:2026-09-11"

// messageFor gives each household a distinguishable message, so the Discord
// stand-in can tell whose digest it was handed.
func messageFor(hh domain.HouseholdID) Message {
	return Message{Title: "digest for " + hh.String(), Description: "line"}
}

func bodyFor(t *testing.T, hh domain.HouseholdID) string {
	t.Helper()
	b, err := json.Marshal(messageFor(hh))
	if err != nil {
		t.Fatalf("encoding message body: %v", err)
	}
	return string(b)
}

// discordStub answers every POST with one status and records the embed title
// of each message it accepted (2xx), so tests assert on what actually reached
// Discord rather than on how many HTTP attempts were made.
type discordStub struct {
	*httptest.Server

	mu        sync.Mutex
	delivered []string
}

func newDiscordStub(t *testing.T, status int) *discordStub {
	t.Helper()
	d := &discordStub{}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p discordPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil || len(p.Embeds) != 1 {
			t.Errorf("discord stub got a payload it cannot read: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if status >= 200 && status < 300 {
			d.mu.Lock()
			d.delivered = append(d.delivered, p.Embeds[0].Title)
			d.mu.Unlock()
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(d.Close)
	return d
}

func (d *discordStub) deliveries() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.delivered)
}

func (d *discordStub) deliveriesFor(hh domain.HouseholdID) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, title := range d.delivered {
		if title == messageFor(hh).Title {
			n++
		}
	}
	return n
}

func newTestNotifier(repo OutboxRepo, webhookURL string) *OutboxNotifier {
	return NewOutboxNotifier(repo, everyone(webhookURL), WithSleep(func(time.Duration) {}))
}

// Isolation tests run once per entry: code that quietly acts for the default
// household passes whichever run has it acting, and fails the other.
var actingAndBystander = []struct {
	name              string
	acting, bystander domain.HouseholdID
}{
	{"the default household acting", hhHome, hhOther},
	{"a second household acting", hhOther, hhHome},
}

func TestSendOnceEmptyMessageRecordsSkippedForThatHouseholdOnly(t *testing.T) {
	for _, tc := range actingAndBystander {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusOK)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			if err := n.SendOnce(context.Background(), tc.acting, digestKey, "digest", Message{}); err != nil {
				t.Fatalf("SendOnce: %v", err)
			}
			if got := repo.row(tc.acting, digestKey).Status; got != store.NotificationSkipped {
				t.Errorf("acting household's row status = %q, want %q", got, store.NotificationSkipped)
			}
			if got := repo.row(tc.bystander, digestKey).Status; got != "" {
				t.Errorf("bystander's row status = %q, want no row: the empty day was not theirs", got)
			}
			if repo.claimCalls != 0 {
				t.Errorf("claimCalls = %d, want 0 (empty message must never claim)", repo.claimCalls)
			}
			if got := discord.deliveries(); got != 0 {
				t.Errorf("discord deliveries = %d, want 0 for an empty message", got)
			}

			if err := n.SendOnce(context.Background(), tc.bystander, digestKey, "digest", messageFor(tc.bystander)); err != nil {
				t.Fatalf("bystander's SendOnce: %v", err)
			}
			if got := discord.deliveriesFor(tc.bystander); got != 1 {
				t.Errorf("bystander's deliveries = %d, want 1: another household's skip must not count as their send", got)
			}
		})
	}
}

func TestSendOnceIsIdempotentOnHouseholdAndKeyTogether(t *testing.T) {
	type send struct {
		hh  domain.HouseholdID
		key string
	}
	cases := []struct {
		name  string
		sends []send
		want  map[domain.HouseholdID]int
	}{
		{
			name:  "one household sending a key twice delivers once",
			sends: []send{{hhHome, digestKey}, {hhHome, digestKey}},
			want:  map[domain.HouseholdID]int{hhHome: 1, hhOther: 0},
		},
		{
			name:  "two households sharing a key each deliver once",
			sends: []send{{hhHome, digestKey}, {hhOther, digestKey}},
			want:  map[domain.HouseholdID]int{hhHome: 1, hhOther: 1},
		},
		{
			name: "two households sharing a key and each repeating it still deliver once each",
			sends: []send{
				{hhHome, digestKey}, {hhOther, digestKey},
				{hhOther, digestKey}, {hhHome, digestKey},
			},
			want: map[domain.HouseholdID]int{hhHome: 1, hhOther: 1},
		},
		{
			name:  "one household with two keys delivers both",
			sends: []send{{hhHome, digestKey}, {hhHome, "heatwave:2026-09-11"}},
			want:  map[domain.HouseholdID]int{hhHome: 2, hhOther: 0},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusOK)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			for i, s := range tc.sends {
				if err := n.SendOnce(context.Background(), s.hh, s.key, "digest", messageFor(s.hh)); err != nil {
					t.Fatalf("SendOnce #%d: %v", i+1, err)
				}
			}

			total := 0
			for hh, want := range tc.want {
				total += want
				if got := discord.deliveriesFor(hh); got != want {
					t.Errorf("deliveries for household %s = %d, want %d", hh, got, want)
				}
			}
			if got := discord.deliveries(); got != total {
				t.Errorf("total deliveries = %d, want %d", got, total)
			}
			for _, s := range tc.sends {
				if got := repo.row(s.hh, s.key).Status; got != store.NotificationSent {
					t.Errorf("row (%s, %s) status = %q, want %q", s.hh, s.key, got, store.NotificationSent)
				}
			}
		})
	}
}

func TestSendOnceConcurrentCallersDeliverOncePerHousehold(t *testing.T) {
	discord := newDiscordStub(t, http.StatusOK)
	repo := newFakeRepo()
	n := newTestNotifier(repo, discord.URL)

	const callersPerHousehold = 8
	var wg sync.WaitGroup
	for _, hh := range []domain.HouseholdID{hhHome, hhOther} {
		for range callersPerHousehold {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := n.SendOnce(context.Background(), hh, digestKey, "digest", messageFor(hh)); err != nil {
					t.Errorf("SendOnce for household %s: %v", hh, err)
				}
			}()
		}
	}
	wg.Wait()

	for _, hh := range []domain.HouseholdID{hhHome, hhOther} {
		if got := discord.deliveriesFor(hh); got != 1 {
			t.Errorf("deliveries for household %s = %d, want exactly 1", hh, got)
		}
	}
}

func TestSendOnceMarksFailedOn404WithPermanentStyleError(t *testing.T) {
	for _, tc := range actingAndBystander {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusNotFound)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			err := n.SendOnce(context.Background(), tc.acting, digestKey, "digest", messageFor(tc.acting))
			if err == nil {
				t.Fatal("SendOnce error = nil, want the discord failure to propagate")
			}
			row := repo.row(tc.acting, digestKey)
			if row.Status != store.NotificationFailed {
				t.Fatalf("acting household's row status = %q, want %q", row.Status, store.NotificationFailed)
			}
			if !strings.Contains(row.LastError, "permanent") {
				t.Errorf("last_error = %q, want it to describe a permanent failure", row.LastError)
			}
			if got := repo.row(tc.bystander, digestKey).Status; got != "" {
				t.Errorf("bystander's row status = %q, want no row", got)
			}
		})
	}
}

// A crash between claim and send leaves a 'claimed' row with no body, because
// that is all store.NotificationRepo.Claim writes. The sweep must settle it
// for the household that claimed it without a delivery, and must leave every
// other household's use of the same key alone.
func TestCrashThenSweepResolvesAtMostOnce(t *testing.T) {
	for _, tc := range actingAndBystander {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusOK)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			repo.seedCrashedClaim(tc.acting, digestKey, "", 0)

			if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
				t.Fatalf("SweepStale: %v", err)
			}
			if got := discord.deliveries(); got != 0 {
				t.Errorf("discord deliveries = %d, want 0 (no body was ever recoverable)", got)
			}
			if got := repo.row(tc.acting, digestKey).Status; got != store.NotificationFailed {
				t.Fatalf("crashed household's row status = %q, want %q (an unrecoverable claim must not stay claimed)", got, store.NotificationFailed)
			}
			if got := repo.row(tc.bystander, digestKey).Status; got != "" {
				t.Fatalf("bystander's row status = %q, want no row: the crash was not theirs", got)
			}

			if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
				t.Fatalf("second SweepStale: %v", err)
			}
			if got := repo.row(tc.acting, digestKey).Attempts; got != 1 {
				t.Errorf("attempts after a second sweep = %d, want 1: a settled row is not swept again", got)
			}

			if err := n.SendOnce(context.Background(), tc.acting, digestKey, "digest", messageFor(tc.acting)); err != nil {
				t.Fatalf("crashed household's SendOnce after the sweep: %v", err)
			}
			if got := discord.deliveriesFor(tc.acting); got != 0 {
				t.Errorf("crashed household's deliveries = %d, want 0: its key is already handled", got)
			}

			if err := n.SendOnce(context.Background(), tc.bystander, digestKey, "digest", messageFor(tc.bystander)); err != nil {
				t.Fatalf("bystander's SendOnce: %v", err)
			}
			if got := discord.deliveriesFor(tc.bystander); got != 1 {
				t.Errorf("bystander's deliveries = %d, want 1: another household's crash must not cost them their digest", got)
			}
		})
	}
}

// The replay branch is dead against today's store (Claim never writes a body;
// see SweepStale's doc comment) and is pinned here for the day that changes.
func TestSweepStaleSettlesEachRowUnderItsOwnHousehold(t *testing.T) {
	type claim struct {
		hh          domain.HouseholdID
		recoverable bool
		attempts    int
		wantStatus  string
	}
	cases := []struct {
		name   string
		claims []claim
	}{
		{
			name: "neither household's body is recoverable",
			claims: []claim{
				{hh: hhHome, wantStatus: store.NotificationFailed},
				{hh: hhOther, wantStatus: store.NotificationFailed},
			},
		},
		{
			name: "one household's body is recoverable",
			claims: []claim{
				{hh: hhHome, wantStatus: store.NotificationFailed},
				{hh: hhOther, recoverable: true, wantStatus: store.NotificationSent},
			},
		},
		{
			name: "both households' bodies are recoverable",
			claims: []claim{
				{hh: hhHome, recoverable: true, wantStatus: store.NotificationSent},
				{hh: hhOther, recoverable: true, wantStatus: store.NotificationSent},
			},
		},
		{
			name: "one household's row has used up its attempts",
			claims: []claim{
				{hh: hhHome, recoverable: true, attempts: 3, wantStatus: store.NotificationClaimed},
				{hh: hhOther, recoverable: true, wantStatus: store.NotificationSent},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusOK)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			for _, c := range tc.claims {
				body := ""
				if c.recoverable {
					body = bodyFor(t, c.hh)
				}
				repo.seedCrashedClaim(c.hh, digestKey, body, c.attempts)
			}

			if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
				t.Fatalf("SweepStale: %v", err)
			}

			for _, c := range tc.claims {
				if got := repo.row(c.hh, digestKey).Status; got != c.wantStatus {
					t.Errorf("household %s row status = %q, want %q", c.hh, got, c.wantStatus)
				}
				wantDeliveries := 0
				if c.wantStatus == store.NotificationSent {
					wantDeliveries = 1
				}
				if got := discord.deliveriesFor(c.hh); got != wantDeliveries {
					t.Errorf("deliveries for household %s = %d, want %d", c.hh, got, wantDeliveries)
				}
			}
		})
	}
}

func TestSweepStaleRecordsAFailedReplayUnderTheRowsHousehold(t *testing.T) {
	for _, tc := range actingAndBystander {
		t.Run(tc.name, func(t *testing.T) {
			discord := newDiscordStub(t, http.StatusNotFound)
			repo := newFakeRepo()
			n := newTestNotifier(repo, discord.URL)

			repo.seedCrashedClaim(tc.acting, digestKey, bodyFor(t, tc.acting), 0)

			if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
				t.Fatalf("SweepStale: %v", err)
			}
			row := repo.row(tc.acting, digestKey)
			if row.Status != store.NotificationFailed {
				t.Fatalf("row status = %q, want %q", row.Status, store.NotificationFailed)
			}
			if !strings.Contains(row.LastError, "permanent") {
				t.Errorf("last_error = %q, want the replay's permanent failure", row.LastError)
			}
			if got := repo.row(tc.bystander, digestKey).Status; got != "" {
				t.Errorf("bystander's row status = %q, want no row", got)
			}
		})
	}
}

func TestSweepStaleLeavesFreshClaimsAlone(t *testing.T) {
	discord := newDiscordStub(t, http.StatusOK)
	repo := newFakeRepo()
	n := newTestNotifier(repo, discord.URL)

	if _, err := repo.Claim(context.Background(), hhHome, digestKey, "digest"); err != nil {
		t.Fatalf("seeding a fresh claim: %v", err)
	}
	if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
		t.Fatalf("SweepStale: %v", err)
	}
	if got := repo.row(hhHome, digestKey).Status; got != store.NotificationClaimed {
		t.Errorf("fresh claim status = %q, want it still %q", got, store.NotificationClaimed)
	}
}

func TestSweepStaleSettlesOtherHouseholdsWhenOneCannotBeSettled(t *testing.T) {
	discord := newDiscordStub(t, http.StatusOK)
	repo := newFakeRepo()
	repo.markErr = map[domain.HouseholdID]error{hhHome: errors.New("connection reset")}
	n := newTestNotifier(repo, discord.URL)

	repo.seedCrashedClaim(hhHome, digestKey, "", 0)
	repo.seedCrashedClaim(hhOther, digestKey, "", 0)

	err := n.SweepStale(context.Background(), 10*time.Minute)
	if err == nil {
		t.Fatal("SweepStale error = nil, want home's failure reported")
	}
	if !strings.Contains(err.Error(), hhHome.String()) {
		t.Errorf("SweepStale error = %q, want it to name household %s", err, hhHome)
	}
	if strings.Contains(err.Error(), hhOther.String()) {
		t.Errorf("SweepStale error = %q, must not name household %s, whose row was settled", err, hhOther)
	}
	if got := repo.row(hhHome, digestKey).Status; got != store.NotificationClaimed {
		t.Errorf("home's row status = %q, want it still %q", got, store.NotificationClaimed)
	}
	if got := repo.row(hhOther, digestKey).Status; got != store.NotificationFailed {
		t.Errorf("other household's row status = %q, want %q", got, store.NotificationFailed)
	}
}

// captureDefaultLogs points both slog's and log's default loggers at a
// buffer for the test, so anything this package logged without being handed
// a logger would show up in it.
func captureDefaultLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prevLogger, prevOut, prevFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(prevLogger)
		// slog.SetDefault redirected log's output to the buffer and does not undo it.
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})
	return &buf
}

func TestOutboxNeverLeaksWebhookURL(t *testing.T) {
	const marker = "leaked-webhook-marker-9f2c"

	cases := []struct {
		name        string
		unreachable bool
		markErr     error
		run         func(n *OutboxNotifier, repo *fakeRepo, body string) error
		wantErr     bool
	}{
		{
			name: "SendOnce against a failing webhook",
			run: func(n *OutboxNotifier, _ *fakeRepo, _ string) error {
				return n.SendOnce(context.Background(), hhHome, digestKey, "digest", messageFor(hhHome))
			},
			wantErr: true,
		},
		{
			name:        "SendOnce against an unreachable webhook",
			unreachable: true,
			run: func(n *OutboxNotifier, _ *fakeRepo, _ string) error {
				return n.SendOnce(context.Background(), hhHome, digestKey, "digest", messageFor(hhHome))
			},
			wantErr: true,
		},
		{
			name:    "SendOnce when the failure cannot be recorded",
			markErr: errors.New("connection reset"),
			run: func(n *OutboxNotifier, _ *fakeRepo, _ string) error {
				return n.SendOnce(context.Background(), hhHome, digestKey, "digest", messageFor(hhHome))
			},
			wantErr: true,
		},
		{
			name: "SweepStale replaying a stored body against a failing webhook",
			run: func(n *OutboxNotifier, repo *fakeRepo, body string) error {
				repo.seedCrashedClaim(hhHome, digestKey, body, 0)
				return n.SweepStale(context.Background(), 10*time.Minute)
			},
		},
		{
			name:    "SweepStale when the failure cannot be recorded",
			markErr: errors.New("connection reset"),
			run: func(n *OutboxNotifier, repo *fakeRepo, body string) error {
				repo.seedCrashedClaim(hhHome, digestKey, body, 0)
				return n.SweepStale(context.Background(), 10*time.Minute)
			},
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureDefaultLogs(t)

			discord := newDiscordStub(t, http.StatusInternalServerError)
			webhookURL := discord.URL + "/webhooks/1/" + marker
			if tc.unreachable {
				discord.Close()
			}

			repo := newFakeRepo()
			if tc.markErr != nil {
				repo.markErr = map[domain.HouseholdID]error{hhHome: tc.markErr}
			}
			n := newTestNotifier(repo, webhookURL)

			err := tc.run(n, repo, bodyFor(t, hhHome))
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), marker) {
				t.Errorf("error leaked the webhook URL: %q", err)
			}
			for _, row := range repo.all() {
				if strings.Contains(row.LastError, marker) {
					t.Errorf("last_error leaked the webhook URL: %q", row.LastError)
				}
			}
			if strings.Contains(logs.String(), marker) {
				t.Errorf("log output leaked the webhook URL: %q", logs.String())
			}
		})
	}
}
