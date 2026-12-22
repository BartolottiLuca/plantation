package web

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/BartolottiLuca/plantation/internal/identity"
)

// registerAccounts mounts what only exists while sign-in is on. While it is off
// the mux answers 404, as for any other path (SPEC §11).
func (s *Server) registerAccounts(mux Mux) {
	if s.Identity == nil {
		return
	}
	mux.HandleFunc("GET /sign-in", s.guard(s.signInGET))
	mux.HandleFunc("POST /sign-in/email", s.guard(s.signInEmailPOST))
	mux.HandleFunc("GET /sign-in/link", s.guard(s.signInLinkGET))
	mux.HandleFunc("POST /sign-in/link", s.guard(s.signInLinkPOST))
	mux.HandleFunc("POST /sign-in/google", s.guard(s.signInGooglePOST))
	mux.HandleFunc("GET "+identity.GoogleCallbackPath, s.guard(s.signInGoogleCallback))
	mux.HandleFunc("POST /sign-out", s.guard(s.signOutPOST))

	mux.HandleFunc("GET /welcome", s.person(s.welcomeGET))
	mux.HandleFunc("POST /welcome/household", s.person(s.welcomeHouseholdPOST))
	mux.HandleFunc("POST /invitations/{id}/accept", s.person(s.acceptInvitationPOST))
	mux.HandleFunc("POST /invitations/{id}/decline", s.person(s.declineInvitationPOST))

	mux.HandleFunc("GET /settings/people", s.readAs(s.peopleGET))
	mux.HandleFunc("POST /settings/people/invite", s.writeAs(s.invitePOST))
	mux.HandleFunc("POST /settings/people/invitations/{id}/delete", s.writeAs(s.revokeInvitationPOST))
	mux.HandleFunc("POST /settings/people/{id}/remove", s.writeAs(s.removeMemberPOST))
	mux.HandleFunc("GET /settings/account", s.readAs(s.accountGET))
	mux.HandleFunc("POST /settings/account/household", s.writeAs(s.useHouseholdPOST))
	mux.HandleFunc("POST /settings/account/sign-out-everywhere", s.person(s.signOutEverywherePOST))
}

type signInData struct {
	page
	Next      string
	Email     string
	Sent      bool
	Error     string
	EmailErr  string
	CanEmail  bool
	CanGoogle bool
}

type signInLinkData struct {
	page
	Token, Next, Email string
}

// barePage is a page for somebody who has no household, or is nobody yet.
func (s *Server) barePage() page {
	return page{Bare: true, StaticQuery: Version}
}

func (s *Server) renderSignIn(w http.ResponseWriter, status int, d signInData) {
	d.page = s.barePage()
	d.Next = identity.SafeNext(d.Next)
	d.CanEmail, d.CanGoogle = s.Identity.CanEmail(), s.Identity.CanGoogle()
	s.render(w, status, "sign_in.html", d)
}

func (s *Server) signInGET(w http.ResponseWriter, r *http.Request) {
	next := identity.SafeNext(r.URL.Query().Get("next"))
	if _, err := s.Actor(r); err == nil || errors.Is(err, ErrNoHousehold) {
		s.redirect(w, r, next)
		return
	}
	s.renderSignIn(w, http.StatusOK, signInData{Next: next})
}

// signInEmailPOST answers with the same page whether or not the address may sign
// in (SPEC §19).
func (s *Server) signInEmailPOST(w http.ResponseWriter, r *http.Request) {
	d := signInData{Next: r.PostFormValue("next"), Email: r.PostFormValue("email")}
	switch err := s.Identity.SendLink(d.Email, d.Next); {
	case errors.Is(err, identity.ErrBadEmail):
		d.EmailErr = "Enter an email address, such as name@example.com"
		s.renderSignIn(w, http.StatusBadRequest, d)
	case errors.Is(err, identity.ErrWayOff):
		s.notFound(w)
	default:
		d.Sent = true
		s.renderSignIn(w, http.StatusOK, d)
	}
}

// signInLinkGET spends nothing: mail scanners open links too.
func (s *Server) signInLinkGET(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	email, err := s.Identity.LinkEmail(r.Context(), q.Get("token"))
	if err != nil {
		s.signInFailed(w, q.Get("next"), err)
		return
	}
	s.render(w, http.StatusOK, "sign_in_link.html", signInLinkData{
		page: s.barePage(), Token: q.Get("token"), Next: identity.SafeNext(q.Get("next")), Email: email,
	})
}

func (s *Server) signInLinkPOST(w http.ResponseWriter, r *http.Request) {
	next := r.PostFormValue("next")
	token, err := s.Identity.RedeemLink(r.Context(), r.PostFormValue("token"))
	if err != nil {
		s.signInFailed(w, next, err)
		return
	}
	s.signedIn(w, r, token, next)
}

func (s *Server) signInGooglePOST(w http.ResponseWriter, r *http.Request) {
	dest, state, err := s.Identity.StartGoogle(r.PostFormValue("next"))
	if err != nil {
		s.signInFailed(w, r.PostFormValue("next"), err)
		return
	}
	s.cookies.set(w, googleCookie, state, identity.GoogleStateLife)
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) signInGoogleCallback(w http.ResponseWriter, r *http.Request) {
	state := s.cookies.read(r, googleCookie)
	s.cookies.clear(w, googleCookie)
	token, next, err := s.Identity.FinishGoogle(r.Context(), state, r.URL.Query())
	if err != nil {
		s.signInFailed(w, next, err)
		return
	}
	s.signedIn(w, r, token, next)
}

func (s *Server) signedIn(w http.ResponseWriter, r *http.Request, token, next string) {
	// The session this one replaces in the browser would otherwise live on unseen.
	s.endSession(r)
	s.cookies.set(w, sessionCookie, token, identity.SessionLongest)
	s.redirect(w, r, identity.SafeNext(next))
}

func (s *Server) endSession(r *http.Request) {
	token := s.cookies.read(r, sessionCookie)
	if token == "" {
		return
	}
	if err := s.Identity.SignOut(r.Context(), token); err != nil {
		slog.Error("ending a session", "err", err)
	}
}

// signInFailed says what to do next. Everybody it tells something about an
// address has just proved that it is theirs.
func (s *Server) signInFailed(w http.ResponseWriter, next string, err error) {
	d := signInData{Next: next}
	status := http.StatusBadRequest
	switch {
	case errors.Is(err, identity.ErrWayOff):
		s.notFound(w)
		return
	case errors.Is(err, identity.ErrLinkSpent):
		status = http.StatusGone
		d.Error = "That link has expired or was already used. Ask for a new one."
	case errors.Is(err, identity.ErrNotAllowed):
		status = http.StatusForbidden
		d.Error = "Nobody has invited this address yet. Ask someone in the household to invite it, then sign in again."
	case errors.Is(err, identity.ErrGoogleCancelled):
		d.Error = "Signing in with Google was cancelled."
	case errors.Is(err, identity.ErrGoogleStale):
		d.Error = "That took too long, or was started in another browser. Try again."
	case errors.Is(err, identity.ErrGoogleUnvouched):
		status = http.StatusForbidden
		d.Error = "Google does not run that address, so it cannot show that it is yours."
		if s.Identity.CanEmail() {
			d.Error += " Ask for a link by email instead."
		}
	default:
		slog.Error("signing in", "err", err)
		status = http.StatusBadGateway
		d.Error = "Signing in did not work. Try again in a moment."
	}
	s.renderSignIn(w, status, d)
}

func (s *Server) signOutPOST(w http.ResponseWriter, r *http.Request) {
	s.endSession(r)
	s.cookies.clear(w, sessionCookie)
	s.redirect(w, r, "/sign-in")
}

func (s *Server) signOutEverywherePOST(w http.ResponseWriter, r *http.Request, a Actor) {
	if err := s.Identity.SignOutEverywhere(r.Context(), a.User.ID); err != nil {
		s.failed(w, a, "signing out everywhere", err)
		return
	}
	s.cookies.clear(w, sessionCookie)
	s.redirect(w, r, "/sign-in")
}
