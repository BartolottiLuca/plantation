package notify

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
)

type fakeTargets struct {
	byHH map[domain.HouseholdID]string
	all  string
	err  error
}

func everyone(url string) *fakeTargets { return &fakeTargets{all: url} }

func (f *fakeTargets) Webhook(_ context.Context, hh domain.HouseholdID) (string, error) {
	if f.err != nil {
		return "", f.err
	}
	if f.byHH != nil {
		return f.byHH[hh], nil
	}
	return f.all, nil
}

func TestEachHouseholdsMessageReachesItsOwnWebhook(t *testing.T) {
	home, other := newDiscordStub(t, http.StatusOK), newDiscordStub(t, http.StatusOK)
	repo := newFakeRepo()
	n := NewOutboxNotifier(repo, &fakeTargets{byHH: map[domain.HouseholdID]string{hhHome: home.URL, hhOther: other.URL}})
	for _, hh := range []domain.HouseholdID{hhHome, hhOther} {
		if err := n.SendOnce(context.Background(), hh, digestKey, "digest", messageFor(hh)); err != nil {
			t.Fatal(err)
		}
		repo.seedCrashedClaim(hh, "ops:swept", bodyFor(t, hh), 0)
	}
	if err := n.SweepStale(context.Background(), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if home.deliveries() != 2 || home.deliveriesFor(hhHome) != 2 {
		t.Errorf("home's webhook got %v, want only home's digest and swept message", home.delivered)
	}
	if other.deliveries() != 2 || other.deliveriesFor(hhOther) != 2 {
		t.Errorf("the other webhook got %v, want only its own two", other.delivered)
	}
}

func TestATargetAddedLaterStillGetsTheSameKey(t *testing.T) {
	discord := newDiscordStub(t, http.StatusOK)
	repo := newFakeRepo()
	targets := everyone("")
	n := NewOutboxNotifier(repo, targets)
	ctx := context.Background()
	for _, msg := range []Message{{}, messageFor(hhHome)} {
		if err := n.SendOnce(ctx, hhHome, digestKey, "digest", msg); err != nil {
			t.Fatal(err)
		}
	}
	if len(repo.all()) != 0 {
		t.Fatalf("rows without a target = %+v, want none", repo.all())
	}
	targets.all = discord.URL
	for range 2 {
		if err := n.SendOnce(ctx, hhHome, digestKey, "digest", messageFor(hhHome)); err != nil {
			t.Fatal(err)
		}
	}
	if discord.deliveries() != 1 {
		t.Errorf("deliveries after adding a target = %d, want 1", discord.deliveries())
	}
}

func TestAFailedTargetReadClaimsNothing(t *testing.T) {
	repo := newFakeRepo()
	n := NewOutboxNotifier(repo, &fakeTargets{err: errors.New("connection reset")})
	if err := n.SendOnce(context.Background(), hhHome, digestKey, "digest", messageFor(hhHome)); err == nil {
		t.Error("SendOnce = nil, want the read failure")
	}
	if len(repo.all()) != 0 {
		t.Errorf("rows = %+v, want none, so the next tick can try again", repo.all())
	}
}

func TestSweepFailsARowWhoseHouseholdLostItsTarget(t *testing.T) {
	repo := newFakeRepo()
	repo.seedCrashedClaim(hhHome, digestKey, bodyFor(t, hhHome), 0)
	if err := NewOutboxNotifier(repo, everyone("")).SweepStale(context.Background(), 10*time.Minute); err != nil {
		t.Fatal(err)
	}
	if row := repo.row(hhHome, digestKey); row.Status != store.NotificationFailed {
		t.Errorf("status = %q, want failed", row.Status)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	var reached atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer elsewhere.Close()
	hook := httptest.NewServer(http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	defer hook.Close()

	for name, opts := range map[string][]OutboxOption{"default client": nil, "given client": {WithHTTPClient(&http.Client{})}} {
		repo := newFakeRepo()
		if err := NewOutboxNotifier(repo, everyone(hook.URL), opts...).SendOnce(context.Background(), hhHome, digestKey, "digest", messageFor(hhHome)); err == nil {
			t.Errorf("%s: a redirect counted as delivered", name)
		}
		if got := repo.row(hhHome, digestKey).Status; got != store.NotificationFailed {
			t.Errorf("%s: status = %q, want failed", name, got)
		}
	}
	if reached.Load() != 0 {
		t.Errorf("the redirect was followed %d times", reached.Load())
	}
}

func TestALongRateLimitDoesNotHoldTheTick(t *testing.T) {
	hook := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"retry_after": 3600}`))
	}))
	defer hook.Close()
	repo := newFakeRepo()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	if err := NewOutboxNotifier(repo, everyone(hook.URL)).SendOnce(ctx, hhHome, digestKey, "digest", messageFor(hhHome)); err == nil {
		t.Error("SendOnce = nil, want the rate limit")
	}
	if took := time.Since(start); took > 900*time.Millisecond {
		t.Errorf("took %s, want no wait at all", took)
	}
	if ctx.Err() != nil || repo.row(hhHome, digestKey).Status != store.NotificationFailed {
		t.Errorf("status = %q, want it recorded as failed while the context still lives", repo.row(hhHome, digestKey).Status)
	}
}

func TestParseWebhook(t *testing.T) {
	for raw, want := range map[string]string{
		"https://discord.com/api/webhooks/123/abc_DEF-9":         "https://discord.com/api/webhooks/123/abc_DEF-9",
		"  https://discord.com/api/webhooks/123/abc\n":           "https://discord.com/api/webhooks/123/abc",
		"https://DISCORD.com/api/v10/webhooks/123/abc":           "https://discord.com/api/v10/webhooks/123/abc",
		"https://ptb.discord.com/api/webhooks/123/abc":           "https://ptb.discord.com/api/webhooks/123/abc",
		"https://canary.discord.com/api/webhooks/123/abc":        "https://canary.discord.com/api/webhooks/123/abc",
		"https://discordapp.com/api/webhooks/123/abc":            "https://discordapp.com/api/webhooks/123/abc",
		"https://discord.com/api/webhooks/123/abc?thread_id=456": "https://discord.com/api/webhooks/123/abc?thread_id=456",
	} {
		if got, err := ParseWebhook(raw); err != nil || got != want {
			t.Errorf("ParseWebhook(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"",
		"discord.com/api/webhooks/123/secret",
		"http://discord.com/api/webhooks/123/secret",
		"https://discord.com:8443/api/webhooks/123/secret",
		"https://user@discord.com/api/webhooks/123/secret",
		"https://discord.com@example.org/api/webhooks/123/secret",
		"https://127.0.0.1/api/webhooks/123/secret",
		"https://[::1]/api/webhooks/123/secret",
		"https://discord.com.example.org/api/webhooks/123/secret",
		"https://example.org/api/webhooks/123/secret",
		"https://evil.discord.com/api/webhooks/123/secret",
		"https://discord.com./api/webhooks/123/secret",
		"https://discord.com/api/webhooks/123/../../secret",
		"https://discord.com/api/webhooks/123%2Fsecret",
		"https://discord.com/api/webhooks/123/secret%2Fmore",
		"https://discord.com/api/webhooks/123/secret/github",
		"https://discord.com/api/webhooks/123",
		"https://discord.com/api/webhooks/123/",
		"https://discord.com/api/webhooks/123/secret?wait=true",
		"https://discord.com/api/webhooks/123/secret?thread_id=1&thread_id=2",
		"https://discord.com/api/webhooks/123/secret?thread_id=secret",
		"https://discord.com/api/webhooks/123/secret#x",
		"https://discord.com/api/webhooks/123/secret\nHost: x",
		"://secret",
	} {
		got, err := ParseWebhook(raw)
		if err == nil {
			t.Errorf("ParseWebhook(%q) = %q, want it refused", raw, got)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("the error for %q quotes it: %v", raw, err)
		}
	}
}
