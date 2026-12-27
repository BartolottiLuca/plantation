package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// Actor is who a request acts as (SPEC §17).
type Actor struct {
	Household domain.Household
	// User is nil while sign-in is off.
	User *domain.User
	// Operator may change the shared catalog.
	Operator bool
}

var (
	// ErrSignedOut means the request carries no live session.
	ErrSignedOut = errors.New("web: not signed in")
	// ErrNoHousehold comes with an Actor whose User is set and belongs to none.
	ErrNoHousehold = errors.New("web: the user has no household")
)

// HouseholdGetter reads a household with its settings. *store.HouseholdRepo
// satisfies it.
type HouseholdGetter interface {
	Get(ctx context.Context, id domain.HouseholdID) (domain.Household, error)
}

// EveryoneIsTheOperator is the resolver while sign-in is off: whoever gets as far
// as the app acts for the one household.
func EveryoneIsTheOperator(households HouseholdGetter, id domain.HouseholdID) func(*http.Request) (Actor, error) {
	return func(r *http.Request) (Actor, error) {
		hh, err := households.Get(r.Context(), id)
		return Actor{Household: hh, Operator: true}, err
	}
}

// WhoeverIsSignedIn is the resolver while sign-in is on.
func WhoeverIsSignedIn(people Identity, households HouseholdGetter, baseURL string) func(*http.Request) (Actor, error) {
	jar := newCookieJar(baseURL)
	return func(r *http.Request) (Actor, error) {
		token := jar.read(r, sessionCookie)
		if token == "" {
			return Actor{}, ErrSignedOut
		}
		session, err := people.Authenticate(r.Context(), token)
		if errors.Is(err, identity.ErrNoSession) {
			return Actor{}, ErrSignedOut
		}
		if err != nil {
			return Actor{}, err
		}
		a := Actor{User: &session.User, Operator: people.IsOperator(session.User)}
		if session.HouseholdID == nil {
			return a, ErrNoHousehold
		}
		a.Household, err = households.Get(r.Context(), *session.HouseholdID)
		return a, err
	}
}

const (
	sessionCookie = "session"
	// googleCookie holds what a browser must bring back from Google.
	googleCookie = "google"
)

// cookieJar names and marks cookies by how the site is reached. The __Host-
// prefix stops another host under the same domain from planting one, and
// browsers refuse it, and Secure, on plain http.
type cookieJar struct{ secure bool }

func newCookieJar(baseURL string) cookieJar {
	return cookieJar{secure: strings.HasPrefix(strings.ToLower(baseURL), "https:")}
}

func (j cookieJar) name(name string) string {
	if j.secure {
		return "__Host-" + name
	}
	return name
}

func (j cookieJar) read(r *http.Request, name string) string {
	c, err := r.Cookie(j.name(name))
	if err != nil {
		return ""
	}
	return c.Value
}

func (j cookieJar) set(w http.ResponseWriter, name, value string, life time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: j.name(name), Value: value, Path: "/", MaxAge: int(life.Seconds()),
		HttpOnly: true, Secure: j.secure, SameSite: http.SameSiteLaxMode,
	})
}

func (j cookieJar) clear(w http.ResponseWriter, name string) {
	j.set(w, name, "", -time.Second)
}

// maxBody is far more than any form here holds.
const maxBody = 1 << 20

// guard is what every page passes through, signed in or not (SPEC §11).
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return s.guarded(func(w http.ResponseWriter, no *refusal) {
		http.Error(w, no.Message, no.pageStatus())
	}, next)
}

func (s *Server) guarded(refuse func(http.ResponseWriter, *refusal), next http.HandlerFunc) http.HandlerFunc {
	return noIndex(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		// A sign-in link carries its token in its URL. Not no-referrer: that turns
		// the Origin of our own forms into "null".
		w.Header().Set("Referrer-Policy", "same-origin")
		if err := s.crossOrigin.Check(r); err != nil {
			refuse(w, &refusal{Code: codeCrossSite, Message: "This request came from another site."})
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		next(w, r)
	})
}

func newCrossOrigin(baseURL string) *http.CrossOriginProtection {
	p := http.NewCrossOriginProtection()
	if u, err := url.Parse(baseURL); err == nil && u.Scheme != "" && u.Host != "" {
		// Only for a proxy that rewrites Host and a browser too old for Sec-Fetch-Site.
		if err := p.AddTrustedOrigin(u.Scheme + "://" + u.Host); err != nil {
			panic("web.NewServer: BaseURL: " + err.Error())
		}
	}
	return p
}

// scopedHandler is a route that acts for one household.
type scopedHandler func(http.ResponseWriter, *http.Request, domain.Household)

// actorHandler is a route that also depends on who is asking.
type actorHandler func(http.ResponseWriter, *http.Request, Actor)

func (h scopedHandler) forActor() actorHandler {
	return func(w http.ResponseWriter, r *http.Request, a Actor) { h(w, r, a.Household) }
}

func (s *Server) read(next scopedHandler) http.HandlerFunc {
	return s.as(false, next.forActor())
}

func (s *Server) write(next scopedHandler) http.HandlerFunc {
	return s.as(true, next.forActor())
}

func (s *Server) readAs(next actorHandler) http.HandlerFunc  { return s.as(false, next) }
func (s *Server) writeAs(next actorHandler) http.HandlerFunc { return s.as(true, next) }

func (s *Server) as(requireWrite bool, next actorHandler) http.HandlerFunc {
	return s.resolved(func(w http.ResponseWriter, r *http.Request, a Actor, homeless bool) {
		if homeless {
			s.redirect(w, r, "/welcome")
			return
		}
		if requireWrite && s.WriteToken != "" && r.Header.Get("Authorization") != "Bearer "+s.WriteToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		// Switching household in one tab must not send another tab's form to the
		// wrong one (SPEC §19).
		if requireWrite {
			if meant := r.PostFormValue("household"); meant != "" && meant != a.Household.ID.String() {
				// htmx shows nothing for a 409, so the page starts over instead.
				w.Header().Set("HX-Refresh", "true")
				http.Error(w, "You have switched household since you opened this form, so nothing was changed. Open the page again and retry.", http.StatusConflict)
				return
			}
		}
		next(w, r, a)
	})
}

// person is a route for somebody signed in, whether or not they have a household.
func (s *Server) person(next actorHandler) http.HandlerFunc {
	return s.resolved(func(w http.ResponseWriter, r *http.Request, a Actor, _ bool) { next(w, r, a) })
}

func (s *Server) resolved(next func(w http.ResponseWriter, r *http.Request, a Actor, homeless bool)) http.HandlerFunc {
	return s.guard(func(w http.ResponseWriter, r *http.Request) {
		a, err := s.Actor(r)
		switch {
		case errors.Is(err, ErrSignedOut):
			s.toSignIn(w, r)
		case errors.Is(err, ErrNoHousehold):
			next(w, r, a, true)
		case err != nil:
			slog.Error("resolving who a request acts as", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		default:
			next(w, r, a, false)
		}
	})
}

// toSignIn remembers the page somebody was on their way to. A form's own content
// is lost: only its page can be come back to.
func (s *Server) toSignIn(w http.ResponseWriter, r *http.Request) {
	var next string
	switch {
	case isHTMX(r):
		if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil {
			next = u.RequestURI()
		}
	case r.Method == http.MethodGet:
		next = r.URL.RequestURI()
	}
	s.redirect(w, r, signInPath(next))
}

func signInPath(next string) string {
	if next = identity.SafeNext(next); next != "/" {
		return "/sign-in?next=" + url.QueryEscape(next)
	}
	return "/sign-in"
}

// failed is internal for a request that may have no household.
func (s *Server) failed(w http.ResponseWriter, a Actor, msg string, err error) {
	slog.Error(msg, "user_id", a.User.ID.String(), "err", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// Identity proves who people are. *identity.Service satisfies it.
type Identity interface {
	CanEmail() bool
	CanGoogle() bool
	CanSignUp() bool
	IsOperator(u domain.User) bool

	SendLink(address, next string) error
	LinkEmail(ctx context.Context, token string) (string, error)
	RedeemLink(ctx context.Context, token string) (string, error)
	StartGoogle(next string) (dest, state string, err error)
	FinishGoogle(ctx context.Context, state string, q url.Values) (session, next string, err error)

	Authenticate(ctx context.Context, token string) (store.Session, error)
	SignOut(ctx context.Context, token string) error
	SignOutEverywhere(ctx context.Context, user domain.UserID) error
	MailInvitation(email, inviter string)
}

// Users is a person's own households and invitations. *store.UserRepo satisfies it.
type Users interface {
	Households(ctx context.Context, user domain.UserID) ([]store.Membership, error)
	UseHousehold(ctx context.Context, user domain.UserID, hh domain.HouseholdID) error
	StartHousehold(ctx context.Context, user domain.UserID, name string, settings domain.HouseholdSettings) (domain.HouseholdID, error)
	Invitations(ctx context.Context, user domain.UserID, now time.Time) ([]store.Invitation, error)
	AcceptInvitation(ctx context.Context, user domain.UserID, id uuid.UUID, now time.Time) error
	DeclineInvitation(ctx context.Context, user domain.UserID, id uuid.UUID) error
}

// Members is a household's people. *store.MemberRepo satisfies it.
type Members interface {
	List(ctx context.Context, hh domain.HouseholdID) ([]store.Member, error)
	Remove(ctx context.Context, hh domain.HouseholdID, user domain.UserID) error
	Invite(ctx context.Context, hh domain.HouseholdID, by domain.UserID, email string, now, expires time.Time) error
	Invitations(ctx context.Context, hh domain.HouseholdID, now time.Time) ([]store.Invitation, error)
	Revoke(ctx context.Context, hh domain.HouseholdID, id uuid.UUID) error
}

var (
	_ Identity        = (*identity.Service)(nil)
	_ Users           = (*store.UserRepo)(nil)
	_ Members         = (*store.MemberRepo)(nil)
	_ HouseholdGetter = (*store.HouseholdRepo)(nil)
)
