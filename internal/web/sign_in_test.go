package web

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/google/uuid"
)

// withoutSession is every route that somebody who is not signed in may use.
var withoutSession = map[string]bool{
	"GET /sign-in":                 true,
	"POST /sign-in/email":          true,
	"GET /sign-in/link":            true,
	"POST /sign-in/link":           true,
	"POST /sign-in/google":         true,
	"GET /sign-in/google/callback": true,
	"POST /sign-out":               true,
	"GET /static/":                 true,
}

// target is a method and path that the pattern matches.
func target(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	path = strings.NewReplacer("{$}", "", "{id}", uuid.NewString(), "{slug}", "water").Replace(path)
	if path == "/static/" {
		path += "style.css"
	}
	return method, path
}

func TestNoRouteWorksWithoutASession(t *testing.T) {
	ui := accounts(t, nil)
	if len(ui.mux.patterns) < 40 {
		t.Fatalf("only %d routes were recorded", len(ui.mux.patterns))
	}
	for _, pattern := range ui.mux.patterns {
		method, path := target(pattern)
		for name, hdr := range map[string]http.Header{
			"no cookie":    {},
			"dead session": {"Cookie": {"__Host-session=" + memberEmail}},
		} {
			t.Run(pattern+" "+name, func(t *testing.T) {
				rec := ui.do(t, method, path, nil, hdr)
				toSignIn := rec.Code == http.StatusSeeOther && strings.HasPrefix(location(t, rec), "/sign-in")
				if withoutSession[pattern] {
					if method == http.MethodGet && toSignIn {
						t.Errorf("sent to %s, though it needs no session", location(t, rec))
					}
					return
				}
				if !toSignIn {
					t.Errorf("= %d to %q, want a redirect to /sign-in", rec.Code, location(t, rec))
				}
				hdr := hdr.Clone()
				hdr.Set("HX-Request", "true")
				if got := ui.do(t, method, path, nil, hdr).Header().Get("HX-Redirect"); !strings.HasPrefix(got, "/sign-in") {
					t.Errorf("HX-Redirect = %q, want /sign-in", got)
				}
			})
		}
	}
}

func TestSignInOffHasNoCookiesAndNoAccountRoutes(t *testing.T) {
	on := accounts(t, nil)
	off := &recordingMux{ServeMux: http.NewServeMux()}
	s, _, _ := testUI(t, func(db *memDB, s *Server) {
		s.Tasks, s.Settings, s.Notifier = newMemTasks(db), memHouseholds{}, fakeNotifier{}
	})
	s.Register(off)
	there := map[string]bool{}
	for _, p := range off.patterns {
		there[p] = true
	}

	added := 0
	for _, pattern := range on.mux.patterns {
		method, path := target(pattern)
		rec := doHdr(t, off, method, path, nil, nil)
		if len(rec.Result().Cookies()) != 0 {
			t.Errorf("%s set a cookie", pattern)
		}
		if there[pattern] {
			continue
		}
		added++
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", pattern, rec.Code)
		}
	}
	if added < 15 {
		t.Errorf("sign-in adds only %d routes: the comparison is wrong", added)
	}
	assertNotContains(t, doGET(t, off, "/settings/household"), "/settings/people", "/settings/account", "Sign out")
}

func TestCrossSitePostsAreRefused(t *testing.T) {
	on := accounts(t, nil)
	off, _, _ := testUI(t, nil)
	offMux := &recordingMux{ServeMux: http.NewServeMux()}
	off.Register(offMux)

	for name, tc := range map[string]struct {
		mux *recordingMux
		hdr http.Header
	}{
		"signed in":   {on.mux, on.as(operatorEmail)},
		"sign-in off": {offMux, http.Header{}},
	} {
		for _, pattern := range tc.mux.patterns {
			method, path := target(pattern)
			if method != http.MethodPost {
				continue
			}
			hdr := tc.hdr.Clone()
			hdr.Set("Sec-Fetch-Site", "cross-site")
			if rec := doHdr(t, tc.mux, method, path, nil, hdr); rec.Code != http.StatusForbidden {
				t.Errorf("%s, %s from another site = %d, want 403", name, pattern, rec.Code)
			}
		}
	}
	if !on.people.sessions[operatorEmail] {
		t.Error("another site signed somebody out")
	}
}

func TestEveryPageForbidsFramingAndKeepsItsURLToItself(t *testing.T) {
	ui := accounts(t, nil)
	for _, path := range []string{"/", "/sign-in", "/sign-in/link?token=" + memberEmail, "/static/style.css"} {
		h := ui.get(t, memberEmail, path).Header()
		if h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") != "same-origin" {
			t.Errorf("%s: X-Frame-Options %q, Referrer-Policy %q", path, h.Get("X-Frame-Options"), h.Get("Referrer-Policy"))
		}
	}
	if got := ui.get(t, memberEmail, "/").Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q: going back after signing out would show the page", got)
	}
}

func TestASessionThatCannotBeCheckedIsAnErrorNotASignOut(t *testing.T) {
	ui := accounts(t, nil)
	hdr := ui.as(memberEmail)
	ui.people.broken = errors.New("no database")
	assertStatus(t, ui.do(t, http.MethodGet, "/", nil, hdr), http.StatusInternalServerError)
}

func TestSignInRemembersWhereYouWereGoing(t *testing.T) {
	ui := accounts(t, nil)
	assertRedirect(t, ui.get(t, "", "/plants?x=1"), "/sign-in?next=%2Fplants%3Fx%3D1")
	assertRedirect(t, ui.get(t, "", "/"), "/sign-in")
	// The page of a form can be come back to, and what was typed cannot.
	assertRedirect(t, ui.post(t, "", "/plants/new", validPlantForm("Lost")), "/sign-in")
	rec := ui.do(t, http.MethodPost, "/settings/tado", nil, http.Header{
		"Hx-Request": {"true"}, "Hx-Current-Url": {siteURL + "/settings/tado"},
	})
	if got := rec.Header().Get("HX-Redirect"); got != "/sign-in?next=%2Fsettings%2Ftado" {
		t.Errorf("HX-Redirect = %q", got)
	}

	page := ui.get(t, "", "/sign-in?next=%2Fplants")
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, `name="next" value="/plants"`, "Continue with Google", "Email me a link")
	assertNoExternalAssets(t, page)
	for _, elsewhere := range []string{"https://evil.example/", "//evil.example", `/\evil.example`, "/sign-in"} {
		q := "/sign-in?next=" + url.QueryEscape(elsewhere)
		assertContains(t, ui.get(t, "", q), `name="next" value="/"`)
		assertRedirect(t, ui.get(t, memberEmail, q), "/")
	}
	assertRedirect(t, ui.get(t, memberEmail, "/sign-in?next=%2Fplants"), "/plants")
}

func TestSignInPageOffersOnlyWhatIsConfigured(t *testing.T) {
	for name, tc := range map[string]struct {
		noEmail, noGoogle bool
		want, wantNot     []string
	}{
		"email alone":  {noGoogle: true, want: []string{"Email me a link"}, wantNot: []string{"Continue with Google"}},
		"google alone": {noEmail: true, want: []string{"Continue with Google"}, wantNot: []string{"Email me a link"}},
	} {
		t.Run(name, func(t *testing.T) {
			ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.noEmail, ui.people.noGoogle = tc.noEmail, tc.noGoogle })
			page := ui.get(t, "", "/sign-in")
			assertContains(t, page, tc.want...)
			assertNotContains(t, page, tc.wantNot...)
			if tc.noEmail {
				assertStatus(t, ui.post(t, "", "/sign-in/email", url.Values{"email": {memberEmail}}), http.StatusNotFound)
			}
			if tc.noGoogle {
				assertStatus(t, ui.post(t, "", "/sign-in/google", nil), http.StatusNotFound)
			}
		})
	}
}

func TestAskingForALinkSaysNothingAboutTheAddress(t *testing.T) {
	ui := accounts(t, nil)
	ask := func(email string) string {
		rec := ui.post(t, "", "/sign-in/email", url.Values{"email": {email}, "next": {"/plants"}})
		assertStatus(t, rec, http.StatusOK)
		return strings.ReplaceAll(html(rec), email, "ADDRESS")
	}
	if ask(memberEmail) != ask(strangerEmail) {
		t.Error("the answer tells a member's address from a stranger's")
	}
	bad := ui.post(t, "", "/sign-in/email", url.Values{"email": {"not an address"}})
	assertStatus(t, bad, http.StatusBadRequest)
	assertContains(t, bad, "Enter an email address", `value="not an address"`)
}

func TestSignInWithALink(t *testing.T) {
	ui := accounts(t, nil)
	link := "/sign-in/link?next=%2Fplants&token=" + url.QueryEscape(memberEmail)
	form := url.Values{"token": {memberEmail}, "next": {"/plants"}}

	// Mail scanners open links, so opening one spends nothing.
	for range 2 {
		page := ui.get(t, "", link)
		assertStatus(t, page, http.StatusOK)
		assertContains(t, page, memberEmail, `name="next" value="/plants"`)
		if len(page.Result().Cookies()) != 0 {
			t.Fatal("opening the link signed somebody in")
		}
	}

	// Whoever was signed in on this browser is signed out, not left behind.
	rec := ui.post(t, operatorEmail, "/sign-in/link", form)
	assertRedirect(t, rec, "/plants")
	if c := cookieNamed(rec, "__Host-session"); c == nil || c.Value != memberEmail {
		t.Fatalf("session cookie = %v", c)
	}
	if ui.people.sessions[operatorEmail] {
		t.Error("the session it replaced is still alive")
	}

	again := ui.post(t, "", "/sign-in/link", form)
	assertStatus(t, again, http.StatusGone)
	assertContains(t, again, "expired or was already used", "Email me a link", `name="next" value="/plants"`)
	assertStatus(t, ui.get(t, "", link), http.StatusGone)

	refused := ui.post(t, "", "/sign-in/link", url.Values{"token": {strangerEmail}})
	assertStatus(t, refused, http.StatusForbidden)
	assertContains(t, refused, "Nobody has invited this address yet")
	if cookieNamed(refused, "__Host-session") != nil {
		t.Error("a stranger was given a session")
	}
	assertRedirect(t, ui.post(t, "", "/sign-in/link", url.Values{"token": {operatorEmail}, "next": {"//evil.example"}}), "/")
}

func TestSignInWithGoogle(t *testing.T) {
	ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.googleAs = memberEmail })
	start := ui.post(t, "", "/sign-in/google", url.Values{"next": {"/plants"}})
	assertRedirect(t, start, "https://google.example/auth")
	state := cookieNamed(start, "__Host-google")
	if state == nil || !state.HttpOnly || state.MaxAge != int(identity.GoogleStateLife.Seconds()) {
		t.Fatalf("state cookie = %v", state)
	}

	hdr := http.Header{"Cookie": {state.Name + "=" + state.Value}}
	back := ui.do(t, http.MethodGet, identity.GoogleCallbackPath+"?code=c&state=s", nil, hdr)
	assertRedirect(t, back, "/plants")
	if c := cookieNamed(back, "__Host-session"); c == nil || c.Value != memberEmail {
		t.Errorf("session cookie = %v", c)
	}
	if c := cookieNamed(back, "__Host-google"); c == nil || c.MaxAge >= 0 {
		t.Errorf("the state cookie outlived the callback: %v", c)
	}

	for name, tc := range map[string]struct {
		err    error
		status int
		says   string
	}{
		"cancelled":     {identity.ErrGoogleCancelled, http.StatusBadRequest, "was cancelled"},
		"another brand": {identity.ErrGoogleUnvouched, http.StatusForbidden, "Ask for a link by email instead"},
		"not invited":   {identity.ErrNotAllowed, http.StatusForbidden, "Nobody has invited"},
		"google down":   {errors.New("dial tcp: secret detail"), http.StatusBadGateway, "Try again in a moment"},
	} {
		t.Run(name, func(t *testing.T) {
			ui.people.googleErr = tc.err
			rec := ui.do(t, http.MethodGet, identity.GoogleCallbackPath, nil, hdr)
			assertStatus(t, rec, tc.status)
			assertContains(t, rec, tc.says)
			assertNotContains(t, rec, "secret detail")
			if cookieNamed(rec, "__Host-session") != nil {
				t.Error("a session was started")
			}
		})
	}
	assertStatus(t, ui.get(t, "", identity.GoogleCallbackPath+"?code=c&state=s"), http.StatusBadRequest)
}

func TestSessionCookieAttributes(t *testing.T) {
	for base, want := range map[string]struct {
		name   string
		secure bool
	}{
		siteURL:                 {"__Host-session", true},
		"http://localhost:8080": {"session", false},
	} {
		t.Run(base, func(t *testing.T) {
			ui := accounts(t, func(_ *accountsUI, s *Server) { s.BaseURL = base })
			rec := ui.post(t, "", "/sign-in/link", url.Values{"token": {memberEmail}})
			c := cookieNamed(rec, want.name)
			if c == nil {
				t.Fatalf("no %s cookie in %v", want.name, rec.Result().Cookies())
			}
			if c.Secure != want.secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
				t.Errorf("cookie = %s", c)
			}
			if c.MaxAge != int((365 * 24 * time.Hour).Seconds()) {
				t.Errorf("Max-Age = %d", c.MaxAge)
			}
		})
	}
}

func TestSigningOut(t *testing.T) {
	ui := accounts(t, nil)
	for _, path := range []string{"/sign-out", "/settings/account/sign-out-everywhere"} {
		rec := ui.post(t, memberEmail, path, nil)
		assertRedirect(t, rec, "/sign-in")
		if c := cookieNamed(rec, "__Host-session"); c == nil || c.MaxAge >= 0 || !c.Secure {
			t.Errorf("%s: cookie = %v, want it removed", path, c)
		}
		if ui.people.sessions[memberEmail] {
			t.Errorf("%s left the session alive", path)
		}
	}
	assertRedirect(t, ui.post(t, "", "/sign-out", nil), "/sign-in")
}

var (
	aForm    = regexp.MustCompile(`(?s)<form.*?</form>`)
	itsRoute = regexp.MustCompile(`method="post" action="([^"]+)"`)
)

// A form that names a thing by its id finds nothing in another household. The
// rest would act on whichever household is in use, so they say which they mean.
func TestFormsSayWhichHouseholdTheyAreFor(t *testing.T) {
	d := &fakeDrafter{res: draftedResult("low")}
	ui := accounts(t, func(_ *accountsUI, s *Server) { s.Drafter, s.Tado = d, &fakeTado{} })
	ui.people.join(strangerEmail, hhA)
	draft := location(t, ui.post(t, operatorEmail, "/species/draft", askForm()))
	deadline := time.Now().Add(5 * time.Second)
	for strings.Contains(html(ui.get(t, operatorEmail, draft)), `hx-get="/drafts/`) {
		if time.Now().After(deadline) {
			t.Fatal("the draft is still pending")
		}
		time.Sleep(5 * time.Millisecond)
	}

	checked := map[string]bool{}
	for _, path := range []string{
		"/plants/new", "/species/new", "/species/new?manual=1", draft, "/settings/household",
		"/settings/tado", "/settings/diagnostics", "/settings/people",
	} {
		page := ui.get(t, operatorEmail, path)
		assertStatus(t, page, http.StatusOK)
		for _, form := range aForm.FindAllString(html(page), -1) {
			m := itsRoute.FindStringSubmatch(form)
			if m == nil {
				t.Errorf("%s has a form that is not a plain POST:\n%s", path, form)
				continue
			}
			checked[m[1]] = true
			if !strings.Contains(form, `name="household" value="`+hhA.String()+`"`) {
				t.Errorf("%s: the form for %s does not say which household it is for", path, m[1])
			}
		}
	}
	for _, want := range []string{
		"/plants/new", "/species/new", "/species/draft", "/settings/household", "/settings/household/webhook",
		"/settings/household/webhook/delete", "/settings/tado", "/settings/test-notification", "/settings/people/invite",
	} {
		if !checked[want] {
			t.Errorf("no page showed the form for %s", want)
		}
	}
}

func TestAFormFromAnotherHouseholdChangesNothing(t *testing.T) {
	ui := accounts(t, nil)
	ui.people.join(memberEmail, hhA) // and still in B
	before := []domain.HouseholdSettings{ui.people.households[hhA].Settings, ui.people.households[hhB].Settings}

	settings := householdSettingsForm()
	settings.Set("household", hhB.String())
	plant := validPlantForm("Lost")
	plant.Set("household", hhB.String())
	for path, form := range map[string]url.Values{"/settings/household": settings, "/plants/new": plant} {
		rec := ui.post(t, memberEmail, path, form)
		assertStatus(t, rec, http.StatusConflict)
		assertContains(t, rec, "You have switched household")
		if rec.Header().Get("HX-Refresh") != "true" {
			t.Errorf("%s: htmx would show nothing", path)
		}
	}
	after := []domain.HouseholdSettings{ui.people.households[hhA].Settings, ui.people.households[hhB].Settings}
	if before[0] != after[0] || before[1] != after[1] || len(ui.db.plants) != 0 {
		t.Error("a refused form changed something")
	}

	settings.Set("household", hhA.String())
	assertStatus(t, ui.post(t, memberEmail, "/settings/household", settings), http.StatusSeeOther)
}

func TestTheActorIsWhoeverIsSignedIn(t *testing.T) {
	ui := accounts(t, nil)
	a := mustCreateIn(t, ui.db, hhA, domain.Plant{Name: "Alpha Fern", SpeciesID: speciesID("monstera-deliciosa"), Location: domain.Indoor, PotDiameterCM: 18, FExposure: 1, Active: true})
	assertContains(t, ui.get(t, operatorEmail, "/plants"), "Alpha Fern")
	assertNotContains(t, ui.get(t, memberEmail, "/plants"), "Alpha Fern")
	assertStatus(t, ui.get(t, memberEmail, "/plants/"+a.ID.String()), http.StatusNotFound)

	// The household somebody works in can be gone by the time it is read.
	delete(ui.people.households, hhB)
	assertStatus(t, ui.get(t, memberEmail, "/plants"), http.StatusInternalServerError)
}
