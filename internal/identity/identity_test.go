package identity

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const (
	operator = "operator@example.com"
	member   = "member@example.com"
	stranger = "stranger@example.com"
)

var start = time.Date(2026, time.March, 3, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type link struct {
	email   string
	expires time.Time
}

type session struct {
	store.Session
	began, expires time.Time
}

// fakeStore is Users and Sessions in memory.
type fakeStore struct {
	mu       sync.Mutex
	allowed  map[string]bool
	users    map[string]domain.User
	sessions map[string]session
	links    map[string]link
	touches  int
}

func (f *fakeStore) Ensure(_ context.Context, email string) (domain.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[email]
	if !ok {
		u = domain.User{ID: domain.UserID(uuid.New()), Email: email}
		f.users[email] = u
	}
	return u, nil
}

func (f *fakeStore) MaySignIn(_ context.Context, email string, _ time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.allowed[email], nil
}

func (f *fakeStore) Create(_ context.Context, h []byte, id domain.UserID, now, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.ID == id {
			f.sessions[string(h)] = session{store.Session{User: u, LastSeenAt: now}, now, expires}
		}
	}
	return nil
}

func (f *fakeStore) Find(_ context.Context, h []byte, now time.Time) (store.Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[string(h)]
	if !ok || !now.Before(s.expires) {
		return store.Session{}, store.ErrNotFound
	}
	return s.Session, nil
}

func (f *fakeStore) Touch(_ context.Context, h []byte, now time.Time, idle, longest time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touches++
	s := f.sessions[string(h)]
	s.LastSeenAt, s.expires = now, now.Add(idle)
	if last := s.began.Add(longest); s.expires.After(last) {
		s.expires = last
	}
	f.sessions[string(h)] = s
	return nil
}

func (f *fakeStore) Delete(_ context.Context, h []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, string(h))
	return nil
}

func (f *fakeStore) DeleteAll(_ context.Context, id domain.UserID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for h, s := range f.sessions {
		if s.User.ID == id {
			delete(f.sessions, h)
		}
	}
	return nil
}

func (f *fakeStore) CreateLink(_ context.Context, h []byte, email string, expires time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.links[string(h)] = link{email, expires}
	return nil
}

func (f *fakeStore) LinkEmail(_ context.Context, h []byte, now time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, ok := f.links[string(h)]
	if !ok || !now.Before(l.expires) {
		return "", store.ErrNotFound
	}
	return l.email, nil
}

func (f *fakeStore) RedeemLink(ctx context.Context, h []byte, now time.Time) (string, error) {
	email, err := f.LinkEmail(ctx, h, now)
	if err == nil {
		f.mu.Lock()
		delete(f.links, string(h))
		f.mu.Unlock()
	}
	return email, err
}

type fakeMailer struct {
	mu   sync.Mutex
	sent []Message
	// gate, when set, holds every Send until it is closed.
	gate chan struct{}
	err  error
}

func (m *fakeMailer) Send(_ context.Context, msg Message) error {
	if m.gate != nil {
		<-m.gate
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, msg)
	return m.err
}

func (m *fakeMailer) to(email string) []Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Message
	for _, msg := range m.sent {
		if msg.To == email {
			out = append(out, msg)
		}
	}
	return out
}

type world struct {
	*Service
	store  *fakeStore
	mailer *fakeMailer
	clock  *fakeClock
}

func newWorld(t *testing.T) world {
	t.Helper()
	w := world{
		store: &fakeStore{
			allowed: map[string]bool{member: true}, users: map[string]domain.User{},
			sessions: map[string]session{}, links: map[string]link{},
		},
		mailer: &fakeMailer{},
		clock:  &fakeClock{now: start},
	}
	w.Service = New(Options{
		Users: w.store, Sessions: w.store, Clock: w.clock, Mailer: w.mailer,
		BaseURL: "https://plants.example.com/", Operator: operator,
	})
	return w
}

// captureLog collects everything logged during the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &out
}

// linkIn returns the link an email holds and the token in it.
func linkIn(t *testing.T, body string) (*url.URL, string) {
	t.Helper()
	for _, word := range strings.Fields(body) {
		if strings.HasPrefix(word, "https://plants.example.com/sign-in/link?") {
			u, err := url.Parse(word)
			if err != nil {
				t.Fatal(err)
			}
			return u, u.Query().Get("token")
		}
	}
	t.Fatalf("no link in %q", body)
	return nil, ""
}

func mustToken(t *testing.T, w world, email string) string {
	t.Helper()
	raw, err := w.MintLink(context.Background(), email)
	if err != nil {
		t.Fatalf("MintLink: %v", err)
	}
	_, token := linkIn(t, raw)
	return token
}

func mustSignIn(t *testing.T, w world, email string) string {
	t.Helper()
	token, err := w.RedeemLink(context.Background(), mustToken(t, w, email))
	if err != nil {
		t.Fatalf("RedeemLink: %v", err)
	}
	return token
}

func TestAnEmailedLinkSignsInOnce(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.SendLink("  Member@Example.com ", "/plants/new?species=x"); err != nil {
		t.Fatalf("SendLink: %v", err)
	}
	w.Wait()
	mails := w.mailer.to(member)
	if len(mails) != 1 {
		t.Fatalf("sent %+v, want one to the member", w.mailer.sent)
	}
	u, token := linkIn(t, mails[0].Body)
	if got := u.Query().Get("next"); got != "/plants/new?species=x" {
		t.Errorf("next = %q", got)
	}
	if _, stored := w.store.links[token]; stored || len(token) < 43 {
		t.Errorf("the token is short, or stored as it is: %q", token)
	}

	for range 2 {
		if got, err := w.LinkEmail(ctx, token); err != nil || got != member {
			t.Fatalf("LinkEmail = %q, %v; opening a link must not spend it", got, err)
		}
	}
	s, err := w.RedeemLink(ctx, token)
	if err != nil {
		t.Fatalf("RedeemLink: %v", err)
	}
	if got, err := w.Authenticate(ctx, s); err != nil || got.User.Email != member {
		t.Errorf("Authenticate = %+v, %v; want the member", got, err)
	}
	if _, err := w.RedeemLink(ctx, token); !errors.Is(err, ErrLinkSpent) {
		t.Errorf("redeeming twice = %v, want ErrLinkSpent", err)
	}
}

func TestALinkDiesAfterFifteenMinutes(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	token := mustToken(t, w, member)
	w.clock.advance(15*time.Minute - time.Second)
	if _, err := w.LinkEmail(ctx, token); err != nil {
		t.Errorf("just inside 15 minutes: %v", err)
	}
	w.clock.advance(time.Second)
	if _, err := w.LinkEmail(ctx, token); !errors.Is(err, ErrLinkSpent) {
		t.Errorf("LinkEmail at 15 minutes = %v, want ErrLinkSpent", err)
	}
	if _, err := w.RedeemLink(ctx, token); !errors.Is(err, ErrLinkSpent) {
		t.Errorf("RedeemLink at 15 minutes = %v, want ErrLinkSpent", err)
	}
}

// Whether an address may sign in must show neither in the answer nor in how
// long it takes.
func TestAskingForALinkGivesNothingAway(t *testing.T) {
	w := newWorld(t)
	logged := captureLog(t)
	w.mailer.gate = make(chan struct{})
	for _, email := range []string{member, stranger} {
		if err := w.SendLink(email, "/"); err != nil {
			t.Errorf("SendLink = %v, want the same nil for everybody, before the mailer is done", err)
		}
	}
	close(w.mailer.gate)
	w.Wait()
	if len(w.mailer.to(member)) != 1 || len(w.mailer.to(stranger)) != 0 {
		t.Errorf("sent %+v, want one email and none to the stranger", w.mailer.sent)
	}
	if len(w.store.links) != 1 {
		t.Errorf("%d links stored, want 1", len(w.store.links))
	}
	if err := w.SendLink("not an address", "/"); !errors.Is(err, ErrBadEmail) {
		t.Errorf("SendLink of nonsense = %v, want ErrBadEmail", err)
	}
	if strings.Contains(logged.String(), "@") {
		t.Errorf("an address was logged: %s", logged)
	}
}

func TestWhoMaySignIn(t *testing.T) {
	for _, c := range []struct {
		name, email string
		open        bool
		want        error
	}{
		{"the operator, with no account yet", operator, false, nil},
		{"somebody with an account or an invitation", member, false, nil},
		{"a stranger", stranger, false, ErrNotAllowed},
		{"a stranger, with sign-up open", stranger, true, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.SignUpOpen = c.open
			if _, err := w.MintLink(context.Background(), c.email); !errors.Is(err, c.want) {
				t.Errorf("MintLink = %v, want %v", err, c.want)
			}
		})
	}
}

func TestALinkIsCheckedAgainWhenItIsSpent(t *testing.T) {
	w := newWorld(t)
	token := mustToken(t, w, member)
	w.store.allowed[member] = false // the invitation was withdrawn
	if _, err := w.RedeemLink(context.Background(), token); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("RedeemLink = %v, want ErrNotAllowed", err)
	}
	if len(w.store.users) != 0 || len(w.store.sessions) != 0 {
		t.Error("a refused sign-in left an account or a session")
	}
}

func TestEmailsAreLimited(t *testing.T) {
	w := newWorld(t)
	logged := captureLog(t)
	ask := func(email string) {
		t.Helper()
		if err := w.SendLink(email, "/"); err != nil {
			t.Fatalf("SendLink = %v; the limit must not show", err)
		}
		w.Wait()
	}
	for range 200 {
		ask(stranger)
	}
	for range mailsPerAddress + 2 {
		ask(member)
	}
	if got := len(w.mailer.to(member)); got != mailsPerAddress {
		t.Errorf("%d emails to one address in an hour, want %d", got, mailsPerAddress)
	}
	ask(operator)
	if len(w.mailer.to(operator)) != 1 {
		t.Error("one address used up another's emails")
	}
	w.MailInvitation(member, operator)
	w.Wait()
	if got := len(w.mailer.to(member)); got != mailsPerAddress {
		t.Error("an invitation went past the limit")
	}

	w.SignUpOpen = true
	for i := range 2 * mailsInAll {
		ask("a" + strings.Repeat("b", i%50) + strings.Repeat("c", i/50) + "@example.com")
	}
	if got := len(w.mailer.sent); got != mailsInAll {
		t.Errorf("%d emails in an hour, want %d", got, mailsInAll)
	}
	w.clock.advance(time.Hour)
	ask(member)
	if got := len(w.mailer.to(member)); got != mailsPerAddress+1 {
		t.Error("the limit did not lift after an hour")
	}
	if strings.Contains(logged.String(), "@") {
		t.Error("an address was logged")
	}
}

func TestAnInvitationEmailSignsNobodyIn(t *testing.T) {
	w := newWorld(t)
	w.MailInvitation("guest@example.com", member)
	w.Wait()
	mails := w.mailer.to("guest@example.com")
	if len(mails) != 1 || !strings.Contains(mails[0].Body, member) || !strings.Contains(mails[0].Body, "https://plants.example.com/sign-in\n") {
		t.Fatalf("sent %+v, want one that names the inviter and the sign-in page", mails)
	}
	if len(w.store.links) != 0 || strings.Contains(mails[0].Body, "token") {
		t.Error("the invitation carries a link that signs in")
	}
}

func TestWithoutAMailer(t *testing.T) {
	w := newWorld(t)
	w.Mailer = nil
	if err := w.SendLink(member, "/"); !errors.Is(err, ErrWayOff) {
		t.Errorf("SendLink = %v, want ErrWayOff", err)
	}
	w.MailInvitation(member, operator)
	w.Wait()
	if mustSignIn(t, w, operator) == "" {
		t.Error("a minted link must still work")
	}
}

func TestSessionsEnd(t *testing.T) {
	const day = 24 * time.Hour
	ctx := context.Background()
	alive := func(w world, token string) bool {
		_, err := w.Authenticate(ctx, token)
		if err != nil && !errors.Is(err, ErrNoSession) {
			t.Fatalf("Authenticate: %v", err)
		}
		return err == nil
	}

	t.Run("after 30 idle days", func(t *testing.T) {
		w := newWorld(t)
		token := mustSignIn(t, w, member)
		w.clock.advance(30*day - time.Second)
		if !alive(w, token) {
			t.Fatal("ended before 30 days")
		}
		w.clock.advance(30 * day)
		if alive(w, token) {
			t.Error("still alive 30 days after its last use")
		}
	})
	t.Run("after a year of use", func(t *testing.T) {
		w := newWorld(t)
		token := mustSignIn(t, w, member)
		var days int
		for alive(w, token) {
			w.clock.advance(day)
			days++
		}
		if days != 365 {
			t.Errorf("a session used every day lasted %d days, want 365", days)
		}
	})
	t.Run("at sign-out", func(t *testing.T) {
		w := newWorld(t)
		here, elsewhere, other := mustSignIn(t, w, member), mustSignIn(t, w, member), mustSignIn(t, w, operator)
		if err := w.SignOut(ctx, here); err != nil {
			t.Fatal(err)
		}
		if alive(w, here) || !alive(w, elsewhere) {
			t.Error("signing out must end this session and no other")
		}
		u, _ := w.store.Ensure(ctx, member)
		if err := w.SignOutEverywhere(ctx, u.ID); err != nil {
			t.Fatal(err)
		}
		if alive(w, elsewhere) || !alive(w, other) {
			t.Error("signing out everywhere must end all of one person's sessions")
		}
	})
	t.Run("a token nobody was given", func(t *testing.T) {
		w := newWorld(t)
		mustSignIn(t, w, member)
		for _, token := range []string{"", "x", newToken()} {
			if alive(w, token) {
				t.Errorf("%q is a session", token)
			}
		}
	})
}

func TestUseIsRecordedOnceADay(t *testing.T) {
	w := newWorld(t)
	token := mustSignIn(t, w, member)
	for range 72 {
		if _, err := w.Authenticate(context.Background(), token); err != nil {
			t.Fatal(err)
		}
		w.clock.advance(time.Hour)
	}
	if w.store.touches != 2 {
		t.Errorf("%d writes in three days of hourly use, want 2", w.store.touches)
	}
}

func TestParseEmail(t *testing.T) {
	for raw, want := range map[string]string{
		"a@example.com":                  "a@example.com",
		"  First.Last+tag@Example.CO.uk": "first.last+tag@example.co.uk",
		"o'brien@xn--bcher-kva.example":  "o'brien@xn--bcher-kva.example",
	} {
		if got, err := ParseEmail(raw); err != nil || got != want {
			t.Errorf("ParseEmail(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"", "a", "@example.com", "a@", "a@localhost", "a b@example.com", "a@exa mple.com", "a@example..com", "a@-x.com",
		"Name <a@example.com>", "<a@example.com>", "a@example.com, b@example.com", `"a b"@example.com`, "a@[127.0.0.1]",
		"a@example.com\r\nBcc: b@example.com", "a\n@example.com", "a@example.com\x00", "é@example.com", "a@b@example.com",
		strings.Repeat("a", 250) + "@example.com",
	} {
		if got, err := ParseEmail(raw); !errors.Is(err, ErrBadEmail) || got != "" {
			t.Errorf("ParseEmail(%q) = %q, %v; want ErrBadEmail", raw, got, err)
		}
	}
}

func TestSafeNext(t *testing.T) {
	for _, ok := range []string{"/", "/plants", "/plants/1?action=water", "/signing-in", "/a%20b", "/?x=https://evil.example"} {
		if got := SafeNext(ok); got != ok {
			t.Errorf("SafeNext(%q) = %q, want it kept", ok, got)
		}
	}
	for _, bad := range []string{
		"", "plants", "//evil.example", "///evil.example", `/\evil.example`, `/a\b`, "https://evil.example", "javascript:alert(1)",
		"/\t/evil.example", "/a\r\nLocation: x", "/a\x00", "/%2F/evil.example/%zz", "/%2fevil.example",
		"/sign-in", "/sign-in?next=/", "/sign-in/link?token=x", "/x/../sign-in", "/./sign-in/google", "/sign%2Din",
		"/" + strings.Repeat("a", 2000),
	} {
		if got := SafeNext(bad); got != "/" {
			t.Errorf("SafeNext(%q) = %q, want /", bad, got)
		}
	}
}
