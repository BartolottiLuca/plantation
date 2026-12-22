package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
)

func hashOf(b byte) []byte {
	h := make([]byte, 32)
	h[0] = b
	return h
}

func TestSessionsAreFoundUntilTheyExpireOrEnd(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewSessionRepo(pool)
	u := mustMember(t, pool, "u@example.com", home)
	loner := mustUser(t, pool, "loner@example.com")
	now := invitedAt
	expires := now.Add(time.Hour)
	for i, user := range []domain.User{u, u, loner} {
		if err := repo.Create(ctx, hashOf(byte(i+1)), user.ID, now, expires); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	got, err := repo.Find(ctx, hashOf(1), now)
	if err != nil || got.User != u || got.HouseholdID == nil || *got.HouseholdID != home || !got.LastSeenAt.Equal(now) {
		t.Errorf("Find = %+v, %v; want %+v in the default household", got, err, u)
	}
	if got, err := repo.Find(ctx, hashOf(3), now); err != nil || got.HouseholdID != nil {
		t.Errorf("Find for somebody with no household = %+v, %v", got, err)
	}
	for name, find := range map[string]func() (Session, error){
		"an unknown token":   func() (Session, error) { return repo.Find(ctx, hashOf(9), now) },
		"an expired session": func() (Session, error) { return repo.Find(ctx, hashOf(1), expires) },
	} {
		if _, err := find(); !errors.Is(err, ErrNotFound) {
			t.Errorf("Find of %s = %v, want ErrNotFound", name, err)
		}
	}

	for range 2 {
		if err := repo.Delete(ctx, hashOf(1)); err != nil {
			t.Fatalf("Delete: %v", err)
		}
	}
	if _, err := repo.Find(ctx, hashOf(1), now); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find after Delete = %v, want ErrNotFound", err)
	}
	if _, err := repo.Find(ctx, hashOf(2), now); err != nil {
		t.Errorf("signing out one browser ended another: %v", err)
	}
	if err := repo.DeleteAll(ctx, u.ID); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
	if _, err := repo.Find(ctx, hashOf(2), now); !errors.Is(err, ErrNotFound) {
		t.Errorf("Find after DeleteAll = %v, want ErrNotFound", err)
	}
	if _, err := repo.Find(ctx, hashOf(3), now); err != nil {
		t.Errorf("DeleteAll ended somebody else's session: %v", err)
	}
}

func TestTouchMovesTheExpiryButNotPastTheLongest(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewSessionRepo(pool)
	u := mustUser(t, pool, "u@example.com")
	const day = 24 * time.Hour
	start := invitedAt
	if err := repo.Create(ctx, hashOf(1), u.ID, start, start.Add(30*day)); err != nil {
		t.Fatal(err)
	}
	expiry := func() time.Duration {
		t.Helper()
		var at time.Time
		if err := pool.QueryRow(ctx, `SELECT expires_at FROM sessions`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at.Sub(start)
	}
	for _, c := range []struct{ used, want time.Duration }{
		{20 * day, 50 * day},
		{340 * day, 365 * day},
	} {
		if err := repo.Touch(ctx, hashOf(1), start.Add(c.used), 30*day, 365*day); err != nil {
			t.Fatalf("Touch: %v", err)
		}
		if got := expiry(); got != c.want {
			t.Errorf("used after %v: expires %v after it began, want %v", c.used, got, c.want)
		}
		if s, err := repo.Find(ctx, hashOf(1), start.Add(c.used)); err != nil || !s.LastSeenAt.Equal(start.Add(c.used)) {
			t.Errorf("last seen = %v, %v; want %v", s.LastSeenAt, err, start.Add(c.used))
		}
	}
}

func TestASignInLinkIsSpentOnce(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewSessionRepo(pool)
	now, expires := invitedAt, invitedAt.Add(15*time.Minute)
	if err := repo.CreateLink(ctx, hashOf(1), "u@example.com", expires); err != nil {
		t.Fatalf("CreateLink: %v", err)
	}
	for range 2 {
		if got, err := repo.LinkEmail(ctx, hashOf(1), now); err != nil || got != "u@example.com" {
			t.Fatalf("LinkEmail = %q, %v; looking must not spend it", got, err)
		}
	}
	for name, f := range map[string]func(context.Context, []byte, time.Time) (string, error){
		"LinkEmail": repo.LinkEmail, "RedeemLink": repo.RedeemLink,
	} {
		if got, err := f(ctx, hashOf(1), expires); !errors.Is(err, ErrNotFound) || got != "" {
			t.Errorf("%s of an expired link = %q, %v; want ErrNotFound", name, got, err)
		}
		if got, err := f(ctx, hashOf(2), now); !errors.Is(err, ErrNotFound) || got != "" {
			t.Errorf("%s of an unknown link = %q, %v; want ErrNotFound", name, got, err)
		}
	}
	if won := race(t, 8, ErrNotFound, func() error {
		got, err := repo.RedeemLink(ctx, hashOf(1), now)
		if err == nil && got != "u@example.com" {
			t.Errorf("RedeemLink = %q", got)
		}
		return err
	}); won != 1 {
		t.Errorf("%d of 8 concurrent redemptions succeeded, want 1", won)
	}
}

func TestSigningInClearsWhatHasExpired(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewSessionRepo(pool)
	u := mustUser(t, pool, "u@example.com")
	now := invitedAt
	if err := repo.CreateLink(ctx, hashOf(1), u.Email, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for i, at := range []time.Time{now, now.Add(2 * time.Hour)} {
		if err := repo.Create(ctx, hashOf(byte(i+1)), u.ID, at, at.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	var sessions, links int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM sessions), (SELECT count(*) FROM sign_in_links)`).Scan(&sessions, &links); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || links != 0 {
		t.Errorf("%d sessions and %d links left, want 1 and 0", sessions, links)
	}
}
