package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	invitedAt = time.Date(2026, time.September, 1, 9, 0, 0, 0, time.UTC)
	fortnight = 14 * 24 * time.Hour
)

func mustUser(t *testing.T, pool *pgxpool.Pool, email string) domain.User {
	t.Helper()
	u, err := NewUserRepo(pool).Ensure(context.Background(), email)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	return u
}

func mustMember(t *testing.T, pool *pgxpool.Pool, email string, hh domain.HouseholdID) domain.User {
	t.Helper()
	u, err := NewUserRepo(pool).EnsureMember(context.Background(), email, hh)
	if err != nil {
		t.Fatalf("EnsureMember: %v", err)
	}
	return u
}

func mustInvite(t *testing.T, pool *pgxpool.Pool, hh domain.HouseholdID, by domain.User, email string) Invitation {
	t.Helper()
	ctx, repo := context.Background(), NewMemberRepo(pool)
	if err := repo.Invite(ctx, hh, by.ID, email, invitedAt, invitedAt.Add(fortnight)); err != nil {
		t.Fatalf("Invite: %v", err)
	}
	open, err := repo.Invitations(ctx, hh, invitedAt)
	if err != nil {
		t.Fatalf("Invitations: %v", err)
	}
	for _, i := range open {
		if i.Email == email {
			return i
		}
	}
	t.Fatalf("invitation not listed: %+v", open)
	return Invitation{}
}

// inUse is the household the user works in, or the zero id when there is none.
func inUse(t *testing.T, pool *pgxpool.Pool, user domain.UserID) domain.HouseholdID {
	t.Helper()
	list, err := NewUserRepo(pool).Households(context.Background(), user)
	if err != nil {
		t.Fatalf("Households: %v", err)
	}
	var out domain.HouseholdID
	for _, m := range list {
		if !m.InUse {
			continue
		}
		if out != (domain.HouseholdID{}) {
			t.Fatalf("two households in use: %+v", list)
		}
		out = m.HouseholdID
	}
	return out
}

func TestEnsureGivesAnAddressOneAccount(t *testing.T) {
	pool := migratedPool(t)
	first := mustUser(t, pool, "a@example.com")
	if again := mustUser(t, pool, "a@example.com"); again != first {
		t.Errorf("second Ensure = %+v, want the same account %+v", again, first)
	}
	if other := mustUser(t, pool, "b@example.com"); other.ID == first.ID {
		t.Error("two addresses share an account")
	}
	for range 2 {
		mustMember(t, pool, "a@example.com", home)
	}
	members, err := NewMemberRepo(pool).List(context.Background(), home)
	if err != nil || len(members) != 1 || members[0].User != first {
		t.Errorf("members = %+v, %v; want the one account once", members, err)
	}
}

func TestMaySignInNeedsAnAccountOrAnOpenInvitation(t *testing.T) {
	pool := migratedPool(t)
	member := mustMember(t, pool, "member@example.com", home)
	mustInvite(t, pool, home, member, "guest@example.com")
	cases := []struct {
		name, email string
		now         time.Time
		want        bool
	}{
		{"has an account", "member@example.com", invitedAt, true},
		{"is invited", "guest@example.com", invitedAt, true},
		{"invitation has expired", "guest@example.com", invitedAt.Add(fortnight), false},
		{"is unknown", "stranger@example.com", invitedAt, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := NewUserRepo(pool).MaySignIn(context.Background(), c.email, c.now)
			if err != nil || got != c.want {
				t.Errorf("MaySignIn = %v, %v; want %v", got, err, c.want)
			}
		})
	}
}

func TestAUserWorksInOneOfTheirHouseholds(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	users, members := NewUserRepo(pool), NewMemberRepo(pool)
	a := mustHousehold(t, NewHouseholdRepo(pool), "A")
	b := mustHousehold(t, NewHouseholdRepo(pool), "B")
	theirs := mustHousehold(t, NewHouseholdRepo(pool), "Theirs")

	u := mustUser(t, pool, "u@example.com")
	if got := inUse(t, pool, u.ID); got != (domain.HouseholdID{}) {
		t.Fatalf("in use before any membership = %s", got)
	}
	mustMember(t, pool, "u@example.com", a)
	mustMember(t, pool, "u@example.com", b)
	for _, hh := range []domain.HouseholdID{a, b} {
		mustMember(t, pool, "partner@example.com", hh)
	}
	if got := inUse(t, pool, u.ID); got != a {
		t.Errorf("in use with none chosen = %s, want the one joined first", got)
	}
	if err := users.UseHousehold(ctx, u.ID, b); err != nil {
		t.Fatalf("UseHousehold: %v", err)
	}
	if err := users.UseHousehold(ctx, u.ID, theirs); !errors.Is(err, ErrNotFound) {
		t.Errorf("UseHousehold of another's = %v, want ErrNotFound", err)
	}
	if got := inUse(t, pool, u.ID); got != b {
		t.Errorf("in use = %s, want the one chosen", got)
	}

	if err := members.Remove(ctx, b, u.ID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := inUse(t, pool, u.ID); got != a {
		t.Errorf("in use after leaving it = %s, want the other", got)
	}
	if err := members.Remove(ctx, a, u.ID); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := inUse(t, pool, u.ID); got != (domain.HouseholdID{}) {
		t.Errorf("in use after leaving every household = %s", got)
	}
}

func TestStartHouseholdIsForSomeoneWhoHasNone(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	users := NewUserRepo(pool)
	u := mustUser(t, pool, "u@example.com")

	hh, err := users.StartHousehold(ctx, u.ID, "Flat", settingsIn(t, "Asia/Kathmandu"))
	if err != nil {
		t.Fatalf("StartHousehold: %v", err)
	}
	got, err := NewHouseholdRepo(pool).Get(ctx, hh)
	if err != nil || got.Name != "Flat" || got.Settings.Zone.String() != "Asia/Kathmandu" {
		t.Errorf("household = %+v, %v", got, err)
	}
	if inUse(t, pool, u.ID) != hh {
		t.Error("the new household is not the one in use")
	}

	if _, err := users.StartHousehold(ctx, u.ID, "Second", settingsIn(t, "UTC")); !errors.Is(err, ErrConflict) {
		t.Errorf("second StartHousehold = %v, want ErrConflict", err)
	}
	other := mustUser(t, pool, "other@example.com")
	if _, err := users.StartHousehold(ctx, other.ID, "No zone", domain.HouseholdSettings{Zone: time.Local}); !errors.Is(err, ErrInvalidTimezone) {
		t.Errorf("StartHousehold with a bad timezone = %v, want ErrInvalidTimezone", err)
	}
	if list, err := NewHouseholdRepo(pool).List(ctx); err != nil || len(list) != 2 {
		t.Errorf("households = %+v, %v; a refused start must leave none behind", list, err)
	}
}

func TestStartHouseholdTwiceAtOnceMakesOne(t *testing.T) {
	pool := migratedPool(t)
	u := mustUser(t, pool, "u@example.com")
	settings := settingsIn(t, "UTC")
	if won := race(t, 4, ErrConflict, func() error {
		_, err := NewUserRepo(pool).StartHousehold(context.Background(), u.ID, "Flat", settings)
		return err
	}); won != 1 {
		t.Errorf("%d of 4 concurrent starts succeeded, want 1", won)
	}
}

// race runs f n times at once and counts the successes. Any error but refusal
// fails the test.
func race(t *testing.T, n int, refusal error, f func() error) int {
	t.Helper()
	start, errs := make(chan struct{}), make(chan error, n)
	for range n {
		go func() {
			<-start
			errs <- f()
		}()
	}
	close(start)
	var won int
	for range n {
		switch err := <-errs; {
		case err == nil:
			won++
		case !errors.Is(err, refusal):
			t.Errorf("concurrent call = %v, want success or %v", err, refusal)
		}
	}
	return won
}

func TestAcceptingAnInvitation(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	users := NewUserRepo(pool)
	host := mustMember(t, pool, "host@example.com", home)
	guest := mustUser(t, pool, "guest@example.com")
	other := mustUser(t, pool, "other@example.com")
	own, err := users.StartHousehold(ctx, guest.ID, "Own", settingsIn(t, "UTC"))
	if err != nil {
		t.Fatal(err)
	}
	inv := mustInvite(t, pool, home, host, guest.Email)

	if got, err := users.Invitations(ctx, guest.ID, invitedAt); err != nil || len(got) != 1 || got[0] != inv {
		t.Fatalf("the guest's invitations = %+v, %v; want %+v", got, err, inv)
	}
	if got, err := users.Invitations(ctx, other.ID, invitedAt); err != nil || len(got) != 0 {
		t.Errorf("somebody else's invitations = %+v, %v; want none", got, err)
	}

	refused := []struct {
		name string
		user domain.User
		id   uuid.UUID
		now  time.Time
	}{
		{"another address's", other, inv.ID, invitedAt},
		{"an expired one", guest, inv.ID, invitedAt.Add(fortnight)},
		{"one that does not exist", guest, uuid.New(), invitedAt},
	}
	for _, c := range refused {
		if err := users.AcceptInvitation(ctx, c.user.ID, c.id, c.now); !errors.Is(err, ErrNotFound) {
			t.Errorf("accepting %s = %v, want ErrNotFound", c.name, err)
		}
	}
	if err := users.DeclineInvitation(ctx, other.ID, inv.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("declining another address's = %v, want ErrNotFound", err)
	}
	if members, _ := NewMemberRepo(pool).List(ctx, home); len(members) != 1 {
		t.Fatalf("a refused invitation changed the members: %+v", members)
	}

	if err := users.AcceptInvitation(ctx, guest.ID, inv.ID, invitedAt); err != nil {
		t.Fatalf("AcceptInvitation: %v", err)
	}
	if got := inUse(t, pool, guest.ID); got != home {
		t.Errorf("in use after accepting = %s, want the new household and not %s", got, own)
	}
	if err := users.AcceptInvitation(ctx, guest.ID, inv.ID, invitedAt); !errors.Is(err, ErrNotFound) {
		t.Errorf("accepting twice = %v, want ErrNotFound", err)
	}

	second := mustInvite(t, pool, home, host, other.Email)
	if err := users.DeclineInvitation(ctx, other.ID, second.ID); err != nil {
		t.Fatalf("DeclineInvitation: %v", err)
	}
	if err := users.AcceptInvitation(ctx, other.ID, second.ID, invitedAt); !errors.Is(err, ErrNotFound) {
		t.Errorf("accepting a declined one = %v, want ErrNotFound", err)
	}
	third := mustInvite(t, pool, home, host, other.Email)
	if err := NewMemberRepo(pool).Revoke(ctx, home, third.ID); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if err := users.AcceptInvitation(ctx, other.ID, third.ID, invitedAt); !errors.Is(err, ErrNotFound) {
		t.Errorf("accepting a withdrawn one = %v, want ErrNotFound", err)
	}
	if members, _ := NewMemberRepo(pool).List(ctx, home); len(members) != 2 {
		t.Errorf("members = %+v, want the host and the guest", members)
	}
}

func TestInviteRenewsRefusesMembersAndStopsAtTheLimit(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewMemberRepo(pool)
	host := mustMember(t, pool, "host@example.com", home)
	invite := func(email string, now time.Time) error {
		return repo.Invite(ctx, home, host.ID, email, now, now.Add(fortnight))
	}

	if err := invite(host.Email, invitedAt); !errors.Is(err, ErrConflict) {
		t.Errorf("inviting a member = %v, want ErrConflict", err)
	}
	for i := range maxOpenInvitations {
		if err := invite(fmt.Sprintf("guest%d@example.com", i), invitedAt); err != nil {
			t.Fatalf("invitation %d: %v", i, err)
		}
	}
	if err := invite("one-too-many@example.com", invitedAt); !errors.Is(err, ErrTooMany) {
		t.Errorf("invitation %d = %v, want ErrTooMany", maxOpenInvitations+1, err)
	}
	later := invitedAt.Add(time.Hour)
	if err := invite("guest0@example.com", later); err != nil {
		t.Errorf("renewing at the limit: %v", err)
	}
	open, err := repo.Invitations(ctx, home, later)
	if err != nil || len(open) != maxOpenInvitations || !open[0].ExpiresAt.Equal(later.Add(fortnight)) {
		t.Errorf("open = %+v, %v; want %d with the first renewed", open, err, maxOpenInvitations)
	}
	// Nine have now expired, which frees their places.
	if err := invite("one-too-many@example.com", invitedAt.Add(fortnight)); err != nil {
		t.Errorf("inviting once others expired: %v", err)
	}
	if open, _ := repo.Invitations(ctx, home, invitedAt.Add(fortnight)); len(open) != 2 {
		t.Errorf("open after expiry = %+v, want 2", open)
	}
}

func TestTheLastMemberCannotLeave(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	repo := NewMemberRepo(pool)
	a := mustMember(t, pool, "a@example.com", home)
	if err := repo.Remove(ctx, home, a.ID); !errors.Is(err, ErrLastMember) {
		t.Fatalf("removing the only member = %v, want ErrLastMember", err)
	}

	for range 10 {
		mustMember(t, pool, "a@example.com", home)
		b := mustMember(t, pool, "b@example.com", home)
		next := make(chan domain.UserID, 2)
		next <- a.ID
		next <- b.ID
		if won := race(t, 2, ErrLastMember, func() error { return repo.Remove(ctx, home, <-next) }); won != 1 {
			t.Fatalf("%d of two members leaving at once succeeded, want 1", won)
		}
	}
}
