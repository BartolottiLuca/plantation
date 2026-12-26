package web

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

const (
	maxHouseholdName  = 100
	defaultDigestHour = 9
)

type invitationView struct {
	ID        uuid.UUID
	Email     string
	Household string
	InvitedBy string
	Until     string
}

func invitationViews(list []store.Invitation, zone *time.Location) []invitationView {
	out := make([]invitationView, len(list))
	for i, inv := range list {
		out[i] = invitationView{
			ID: inv.ID, Email: inv.Email, Household: inv.HouseholdName, InvitedBy: inv.InvitedBy,
			Until: domain.TodayIn(inv.ExpiresAt, zone).String(),
		}
	}
	return out
}

type memberView struct {
	ID    domain.UserID
	Email string
	Since string
	You   bool
}

type peopleData struct {
	page
	Household   string
	Members     []memberView
	Invitations []invitationView
	Invited     bool
	CanEmail    bool
	Email       string
	Error       string // about the invitation form
	Notice      string // about the members
}

func (s *Server) peopleGET(w http.ResponseWriter, r *http.Request, a Actor) {
	s.renderPeople(w, r, a, http.StatusOK, peopleData{Invited: r.URL.Query().Get("invited") == "1"})
}

func (s *Server) renderPeople(w http.ResponseWriter, r *http.Request, a Actor, status int, d peopleData) {
	hh := a.Household
	members, err := s.Members.List(r.Context(), hh.ID)
	if err != nil {
		s.internal(w, hh, "listing members", err)
		return
	}
	open, err := s.Members.Invitations(r.Context(), hh.ID, s.Clock.Now())
	if err != nil {
		s.internal(w, hh, "listing invitations", err)
		return
	}
	d.page = s.settingsPage(r, hh, "people")
	d.Household = hh.Name
	d.CanEmail = s.Identity.CanEmail()
	for _, m := range members {
		d.Members = append(d.Members, memberView{
			ID: m.User.ID, Email: m.User.Email, You: m.User.ID == a.User.ID,
			Since: domain.TodayIn(m.JoinedAt, hh.Settings.Zone).String(),
		})
	}
	d.Invitations = invitationViews(open, hh.Settings.Zone)
	s.render(w, status, "settings_people.html", d)
}

func (s *Server) invitePOST(w http.ResponseWriter, r *http.Request, a Actor) {
	d := peopleData{Email: strings.TrimSpace(r.PostFormValue("email"))}
	email, err := identity.ParseEmail(d.Email)
	if err != nil {
		d.Error = "Enter an email address, such as name@example.com"
		s.renderPeople(w, r, a, http.StatusBadRequest, d)
		return
	}
	now := s.Clock.Now()
	err = s.Members.Invite(r.Context(), a.Household.ID, a.User.ID, email, now, now.Add(identity.InvitationLife))
	switch {
	case errors.Is(err, store.ErrConflict):
		d.Error = "That address is already a member"
		s.renderPeople(w, r, a, http.StatusConflict, d)
	case errors.Is(err, store.ErrTooMany):
		d.Error = "There are too many open invitations. Withdraw one first"
		s.renderPeople(w, r, a, http.StatusConflict, d)
	case err != nil:
		s.internal(w, a.Household, "inviting", err)
	default:
		s.Identity.MailInvitation(email, a.User.Email)
		s.redirect(w, r, "/settings/people?invited=1")
	}
}

func (s *Server) revokeInvitationPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	switch err := s.Members.Revoke(r.Context(), a.Household.ID, id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w)
	case err != nil:
		s.internal(w, a.Household, "revoking an invitation", err)
	default:
		s.redirect(w, r, "/settings/people")
	}
}

func (s *Server) removeMemberPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	user := domain.UserID(id)
	switch err := s.Members.Remove(r.Context(), a.Household.ID, user); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w)
	case errors.Is(err, store.ErrLastMember):
		s.renderPeople(w, r, a, http.StatusConflict, peopleData{
			Notice: "The last person in a household cannot leave it: nobody would be left to look after its plants.",
		})
	case err != nil:
		s.internal(w, a.Household, "removing a member", err)
	case user == a.User.ID:
		s.redirect(w, r, "/")
	default:
		s.redirect(w, r, "/settings/people")
	}
}

type accountData struct {
	page
	Email       string
	Households  []store.Membership
	Invitations []invitationView
}

func (s *Server) accountGET(w http.ResponseWriter, r *http.Request, a Actor) {
	households, err := s.Users.Households(r.Context(), a.User.ID)
	if err != nil {
		s.failed(w, a, "listing a user's households", err)
		return
	}
	received, err := s.Users.Invitations(r.Context(), a.User.ID, s.Clock.Now())
	if err != nil {
		s.failed(w, a, "listing a user's invitations", err)
		return
	}
	s.render(w, http.StatusOK, "settings_account.html", accountData{
		page: s.settingsPage(r, a.Household, "account"), Email: a.User.Email,
		Households: households, Invitations: invitationViews(received, a.Household.Settings.Zone),
	})
}

func (s *Server) useHouseholdPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	id, err := uuid.Parse(r.PostFormValue("use"))
	if err != nil {
		s.notFound(w)
		return
	}
	switch err := s.Users.UseHousehold(r.Context(), a.User.ID, domain.HouseholdID(id)); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w)
	case err != nil:
		s.failed(w, a, "switching household", err)
	default:
		s.redirect(w, r, "/")
	}
}

type welcomeData struct {
	page
	Email       string
	Invitations []invitationView
	CanStart    bool
	Name        string
	Timezone    string
	Errors      map[string]string
}

func (s *Server) welcomeGET(w http.ResponseWriter, r *http.Request, a Actor) {
	if a.hasHousehold() {
		s.redirect(w, r, "/")
		return
	}
	s.renderWelcome(w, r, a, http.StatusOK, welcomeData{})
}

func (a Actor) hasHousehold() bool { return a.Household.ID != domain.HouseholdID{} }

func (s *Server) renderWelcome(w http.ResponseWriter, r *http.Request, a Actor, status int, d welcomeData) {
	received, err := s.Users.Invitations(r.Context(), a.User.ID, s.Clock.Now())
	if err != nil {
		s.failed(w, a, "listing a user's invitations", err)
		return
	}
	d.page, d.Email, d.CanStart = s.barePage(), a.User.Email, s.Identity.CanSignUp()
	d.Invitations = invitationViews(received, time.UTC)
	s.render(w, status, "welcome.html", d)
}

func (s *Server) welcomeHouseholdPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	if !s.Identity.CanSignUp() {
		http.Error(w, "new households are not open here", http.StatusForbidden)
		return
	}
	d := welcomeData{
		Name: strings.TrimSpace(r.PostFormValue("name")), Timezone: strings.TrimSpace(r.PostFormValue("timezone")),
		Errors: map[string]string{},
	}
	if n := len([]rune(d.Name)); n == 0 || n > maxHouseholdName {
		d.Errors["name"] = "Give it a name of up to 100 characters"
	}
	zone, err := parseZone(d.Timezone)
	if err != nil {
		d.Errors["timezone"] = unknownTimezone
	}
	if len(d.Errors) == 0 {
		_, err = s.Users.StartHousehold(r.Context(), a.User.ID, d.Name, domain.HouseholdSettings{Zone: zone, DigestHour: defaultDigestHour})
		switch {
		// Somebody who already has one has clicked twice.
		case err == nil, errors.Is(err, store.ErrConflict):
			s.redirect(w, r, "/")
			return
		case errors.Is(err, store.ErrInvalidTimezone):
			d.Errors["timezone"] = unknownTimezone
		default:
			s.failed(w, a, "starting a household", err)
			return
		}
	}
	s.renderWelcome(w, r, a, http.StatusBadRequest, d)
}

func (s *Server) acceptInvitationPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	switch err := s.Users.AcceptInvitation(r.Context(), a.User.ID, id, s.Clock.Now()); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w)
	case err != nil:
		s.failed(w, a, "accepting an invitation", err)
	default:
		s.redirect(w, r, "/")
	}
}

func (s *Server) declineInvitationPOST(w http.ResponseWriter, r *http.Request, a Actor) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	switch err := s.Users.DeclineInvitation(r.Context(), a.User.ID, id); {
	case errors.Is(err, store.ErrNotFound):
		s.notFound(w)
	case err != nil:
		s.failed(w, a, "declining an invitation", err)
	case a.hasHousehold():
		s.redirect(w, r, "/settings/account")
	default:
		s.redirect(w, r, "/welcome")
	}
}
