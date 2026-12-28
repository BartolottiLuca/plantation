package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const (
	operatorEmail = "operator@example.com"
	memberEmail   = "member@example.com"
	strangerEmail = "stranger@example.com"
	siteURL       = "https://plantation.example"
)

type memInvitation struct {
	store.Invitation
	household domain.HouseholdID
}

// memPeople is Identity, Users, and the households they have. A session's token
// is its owner's address, and so is a sign-in link's.
type memPeople struct {
	users      map[string]domain.User
	households map[domain.HouseholdID]domain.Household
	members    map[domain.HouseholdID][]domain.UserID
	using      map[domain.UserID]domain.HouseholdID
	invited    []memInvitation
	sessions   map[string]bool
	spent      map[string]bool

	noEmail, noGoogle, signUp bool
	broken                    error // what Authenticate fails with
	linksTo, invitationsTo    []string
	googleErr                 error
	googleAs                  string // whom Google says this is
}

func newMemPeople() *memPeople {
	return &memPeople{
		users: map[string]domain.User{},
		households: map[domain.HouseholdID]domain.Household{
			hhA: {ID: hhA, Name: "Alpha", Settings: testHouseholdSettings()},
			hhB: {ID: hhB, Name: "Beta", Settings: testHouseholdSettings()},
		},
		members:  map[domain.HouseholdID][]domain.UserID{},
		using:    map[domain.UserID]domain.HouseholdID{},
		sessions: map[string]bool{},
		spent:    map[string]bool{},
	}
}

func (m *memPeople) user(email string) domain.User {
	u, ok := m.users[email]
	if !ok {
		u = domain.User{ID: domain.UserID(uuid.New()), Email: email}
		m.users[email] = u
	}
	return u
}

// join makes email a member, with the household in use.
func (m *memPeople) join(email string, hh domain.HouseholdID) domain.User {
	u := m.user(email)
	m.members[hh] = append(m.members[hh], u.ID)
	m.using[u.ID] = hh
	return u
}

func (m *memPeople) emailOf(id domain.UserID) string {
	for email, u := range m.users {
		if u.ID == id {
			return email
		}
	}
	return ""
}

func (m *memPeople) CanEmail() bool                { return !m.noEmail }
func (m *memPeople) CanGoogle() bool               { return !m.noGoogle }
func (m *memPeople) CanSignUp() bool               { return m.signUp }
func (m *memPeople) IsOperator(u domain.User) bool { return u.Email == operatorEmail }

func (m *memPeople) SendLink(address, _ string) error {
	if m.noEmail {
		return identity.ErrWayOff
	}
	email, err := identity.ParseEmail(address)
	if err != nil {
		return err
	}
	m.linksTo = append(m.linksTo, email)
	return nil
}

func (m *memPeople) LinkEmail(_ context.Context, token string) (string, error) {
	if !strings.Contains(token, "@") || m.spent[token] {
		return "", identity.ErrLinkSpent
	}
	return token, nil
}

func (m *memPeople) RedeemLink(ctx context.Context, token string) (string, error) {
	email, err := m.LinkEmail(ctx, token)
	if err != nil {
		return "", err
	}
	m.spent[token] = true
	return m.signIn(email)
}

func (m *memPeople) signIn(email string) (string, error) {
	if _, known := m.users[email]; !known && !m.signUp {
		return "", identity.ErrNotAllowed
	}
	m.user(email)
	m.sessions[email] = true
	return email, nil
}

func (m *memPeople) StartGoogle(next string) (string, string, error) {
	if m.noGoogle {
		return "", "", identity.ErrWayOff
	}
	return "https://google.example/auth", "to:" + next, nil
}

func (m *memPeople) FinishGoogle(_ context.Context, state string, _ url.Values) (string, string, error) {
	next, ours := strings.CutPrefix(state, "to:")
	if !ours {
		return "", "", identity.ErrGoogleStale
	}
	if m.googleErr != nil {
		return "", "", m.googleErr
	}
	token, err := m.signIn(m.googleAs)
	return token, next, err
}

func (m *memPeople) Authenticate(_ context.Context, token string) (store.Session, error) {
	if m.broken != nil {
		return store.Session{}, m.broken
	}
	if !m.sessions[token] {
		return store.Session{}, identity.ErrNoSession
	}
	u := m.users[token]
	s := store.Session{User: u, LastSeenAt: testNow}
	if hh, ok := m.using[u.ID]; ok {
		s.HouseholdID = &hh
	}
	return s, nil
}

func (m *memPeople) SignOut(_ context.Context, token string) error {
	delete(m.sessions, token)
	return nil
}

func (m *memPeople) SignOutEverywhere(ctx context.Context, user domain.UserID) error {
	return m.SignOut(ctx, m.emailOf(user))
}

func (m *memPeople) MailInvitation(email, _ string) {
	m.invitationsTo = append(m.invitationsTo, email)
}

func (m *memPeople) Get(_ context.Context, id domain.HouseholdID) (domain.Household, error) {
	hh, ok := m.households[id]
	if !ok {
		return domain.Household{}, store.ErrNotFound
	}
	return hh, nil
}

func (m *memPeople) UpdateSettings(_ context.Context, id domain.HouseholdID, s domain.HouseholdSettings) error {
	hh := m.households[id]
	hh.Settings = s
	m.households[id] = hh
	return nil
}

func (m *memPeople) Households(_ context.Context, user domain.UserID) ([]store.Membership, error) {
	var out []store.Membership
	for _, id := range []domain.HouseholdID{hhA, hhB} {
		if slices.Contains(m.members[id], user) {
			out = append(out, store.Membership{HouseholdID: id, Name: m.households[id].Name, InUse: m.using[user] == id})
		}
	}
	return out, nil
}

func (m *memPeople) UseHousehold(_ context.Context, user domain.UserID, hh domain.HouseholdID) error {
	if !slices.Contains(m.members[hh], user) {
		return store.ErrNotFound
	}
	m.using[user] = hh
	return nil
}

func (m *memPeople) StartHousehold(_ context.Context, user domain.UserID, name string, settings domain.HouseholdSettings) (domain.HouseholdID, error) {
	if _, has := m.using[user]; has {
		return domain.HouseholdID{}, store.ErrConflict
	}
	id := domain.HouseholdID(uuid.New())
	m.households[id] = domain.Household{ID: id, Name: name, Settings: settings}
	m.join(m.emailOf(user), id)
	return id, nil
}

func (m *memPeople) Invitations(_ context.Context, user domain.UserID, now time.Time) ([]store.Invitation, error) {
	return m.invitations(func(i memInvitation) bool { return i.Email == m.emailOf(user) && now.Before(i.ExpiresAt) }), nil
}

func (m *memPeople) invitations(keep func(memInvitation) bool) []store.Invitation {
	var out []store.Invitation
	for _, i := range m.invited {
		if keep(i) {
			out = append(out, i.Invitation)
		}
	}
	return out
}

// take removes the invitation and reports whether it was there to remove.
func (m *memPeople) take(match func(memInvitation) bool) (memInvitation, error) {
	i := slices.IndexFunc(m.invited, match)
	if i < 0 {
		return memInvitation{}, store.ErrNotFound
	}
	inv := m.invited[i]
	m.invited = slices.Delete(m.invited, i, i+1)
	return inv, nil
}

func (m *memPeople) AcceptInvitation(_ context.Context, user domain.UserID, id uuid.UUID, now time.Time) error {
	email := m.emailOf(user)
	inv, err := m.take(func(i memInvitation) bool { return i.ID == id && i.Email == email && now.Before(i.ExpiresAt) })
	if err != nil {
		return err
	}
	m.join(email, inv.household)
	return nil
}

func (m *memPeople) DeclineInvitation(_ context.Context, user domain.UserID, id uuid.UUID) error {
	_, err := m.take(func(i memInvitation) bool { return i.ID == id && i.Email == m.emailOf(user) })
	return err
}

// memMembers is the household's side of memPeople.
type memMembers struct{ *memPeople }

func (m memMembers) List(_ context.Context, hh domain.HouseholdID) ([]store.Member, error) {
	var out []store.Member
	for _, id := range m.members[hh] {
		out = append(out, store.Member{User: m.users[m.emailOf(id)], JoinedAt: testNow.AddDate(0, -1, 0)})
	}
	return out, nil
}

func (m memMembers) Remove(_ context.Context, hh domain.HouseholdID, user domain.UserID) error {
	i := slices.Index(m.members[hh], user)
	if i < 0 {
		return store.ErrNotFound
	}
	if len(m.members[hh]) == 1 {
		return store.ErrLastMember
	}
	m.members[hh] = slices.Delete(m.members[hh], i, i+1)
	if m.using[user] == hh {
		delete(m.using, user)
	}
	return nil
}

func (m memMembers) Invite(_ context.Context, hh domain.HouseholdID, by domain.UserID, email string, _, expires time.Time) error {
	if u, ok := m.users[email]; ok && slices.Contains(m.members[hh], u.ID) {
		return store.ErrConflict
	}
	if len(m.members[hh])+len(m.invited) > 10 {
		return store.ErrTooMany
	}
	m.invited = append(m.invited, memInvitation{store.Invitation{
		ID: uuid.New(), Email: email, HouseholdName: m.households[hh].Name, InvitedBy: m.emailOf(by), ExpiresAt: expires,
	}, hh})
	return nil
}

func (m memMembers) Invitations(_ context.Context, hh domain.HouseholdID, now time.Time) ([]store.Invitation, error) {
	return m.invitations(func(i memInvitation) bool { return i.household == hh && now.Before(i.ExpiresAt) }), nil
}

func (m memMembers) Revoke(_ context.Context, hh domain.HouseholdID, id uuid.UUID) error {
	_, err := m.take(func(i memInvitation) bool { return i.ID == id && i.household == hh })
	return err
}

// recordingMux remembers what Register mounts, so a test covers a new route
// without anyone adding it to a list.
type recordingMux struct {
	*http.ServeMux
	patterns []string
}

func (m *recordingMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, h)
}

// pages is what was mounted but for the API, whose own tests cover it.
func (m *recordingMux) pages() []string {
	return slices.DeleteFunc(slices.Clone(m.patterns), func(p string) bool { return strings.Contains(p, apiPrefix) })
}

type accountsUI struct {
	people *memPeople
	db     *memDB
	rooms  *memRooms
	server *Server
	mux    *recordingMux
}

// accounts is the app with sign-in on: the operator in A, a member in B.
func accounts(t *testing.T, extra func(*accountsUI, *Server)) *accountsUI {
	t.Helper()
	clock := &care.NoopClock{Instant: testNow}
	ui := &accountsUI{people: newMemPeople(), db: newMem(clock), rooms: newMemRooms(), mux: &recordingMux{ServeMux: http.NewServeMux()}}
	ui.people.join(operatorEmail, hhA)
	ui.people.join(memberEmail, hhB)
	ui.db.addSpecies(fixtureSpecies())
	opts := Server{
		Identity: ui.people, Users: ui.people, Members: memMembers{ui.people}, Settings: ui.people,
		Plants: ui.db, Species: memSpecies{ui.db}, Events: ui.db, Tasks: newMemTasks(ui.db),
		Targets: memTargets{hhA: secretWebhook, hhB: secretWebhook}, Notifier: fakeNotifier{},
		Rooms: ui.rooms, Climate: ui.rooms, Tokens: &memTokens{},
		Drafts: &fakeDrafts{}, DraftBudgetMicros: 1_000_000,
		Clock: clock, BaseURL: siteURL,
	}
	if extra != nil {
		extra(ui, &opts)
	}
	opts.Actor = WhoeverIsSignedIn(ui.people, ui.people, opts.BaseURL)
	ui.server = NewServer(opts)
	ui.server.Register(ui.mux)
	return ui
}

// as is a browser in which email is signed in; "" is one in which nobody is.
func (ui *accountsUI) as(email string) http.Header {
	if email == "" {
		return http.Header{}
	}
	ui.people.sessions[email] = true
	return http.Header{"Cookie": {ui.server.cookies.name(sessionCookie) + "=" + email}}
}

func (ui *accountsUI) get(t *testing.T, email, path string) *httptest.ResponseRecorder {
	t.Helper()
	return ui.do(t, http.MethodGet, path, nil, ui.as(email))
}

func (ui *accountsUI) post(t *testing.T, email, path string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return ui.do(t, http.MethodPost, path, form, ui.as(email))
}

func (ui *accountsUI) do(t *testing.T, method, path string, form url.Values, hdr http.Header) *httptest.ResponseRecorder {
	t.Helper()
	return doHdr(t, ui.mux, method, path, form, hdr)
}

func doHdr(t *testing.T, h http.Handler, method, path string, form url.Values, hdr http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertRedirect(t *testing.T, rec *httptest.ResponseRecorder, want string) {
	t.Helper()
	assertStatus(t, rec, http.StatusSeeOther)
	if got := location(t, rec); got != want {
		t.Fatalf("Location = %q, want %q", got, want)
	}
}

func cookieNamed(rec *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}
