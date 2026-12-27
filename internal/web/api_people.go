package web

import (
	"fmt"
	"strings"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/google/uuid"
)

type apiUser struct {
	ID    uuid.UUID `json:"id"`
	Email string    `json:"email"`
}

type apiMe struct {
	User              *apiUser      `json:"user" doc:"Null while sign-in is off."`
	Operator          bool          `json:"operator" doc:"May change the shared catalog."`
	Household         *apiHousehold `json:"household" doc:"The one that requests act for. Null for somebody who has none."`
	MayStartHousehold bool          `json:"may_start_household"`
	Features          apiFeatures   `json:"features"`
}

// apiFeatures is what this deployment has switched on.
type apiFeatures struct {
	SignIn        bool `json:"sign_in"`
	SpeciesDrafts bool `json:"species_drafts"`
	Tado          bool `json:"tado"`
	Notifications bool `json:"notifications"`
}

func (s *Server) apiMe(c *apiCall, _ nothing) (apiMe, error) {
	out := apiMe{
		Operator:          c.Operator,
		MayStartHousehold: s.Identity != nil && !c.hasHousehold() && s.Identity.CanSignUp(),
		Features: apiFeatures{
			SignIn: s.Identity != nil, SpeciesDrafts: s.draftingEnabled(), Tado: s.Tado != nil, Notifications: s.Notifier != nil,
		},
	}
	if c.User != nil {
		out.User = &apiUser{ID: uuid.UUID(c.User.ID), Email: c.User.Email}
	}
	if c.hasHousehold() {
		out.Household = &apiHousehold{ID: uuid.UUID(c.Household.ID), Name: c.Household.Name}
	}
	return out, nil
}

type apiPeople struct {
	Members     []apiMember         `json:"members"`
	Invitations []apiSentInvitation `json:"invitations" doc:"Those nobody has answered yet."`
}

type apiMember struct {
	apiUser
	JoinedAt time.Time `json:"joined_at"`
	You      bool      `json:"you"`
}

type apiSentInvitation struct {
	ID        uuid.UUID `json:"id"`
	Email     string    `json:"email"`
	InvitedBy string    `json:"invited_by" doc:"A member's address."`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) apiPeople(c *apiCall, _ nothing) (apiPeople, error) {
	members, err := s.Members.List(c.Context(), c.Household.ID)
	if err != nil {
		return apiPeople{}, fmt.Errorf("listing members: %w", err)
	}
	open, err := s.Members.Invitations(c.Context(), c.Household.ID, s.Clock.Now())
	if err != nil {
		return apiPeople{}, fmt.Errorf("listing invitations: %w", err)
	}
	var out apiPeople
	for _, m := range members {
		out.Members = append(out.Members, apiMember{
			apiUser: apiUser{ID: uuid.UUID(m.User.ID), Email: m.User.Email}, JoinedAt: m.JoinedAt, You: m.User.ID == c.User.ID,
		})
	}
	for _, i := range open {
		out.Invitations = append(out.Invitations, apiSentInvitation{ID: i.ID, Email: i.Email, InvitedBy: i.InvitedBy, ExpiresAt: i.ExpiresAt})
	}
	return out, nil
}

func (s *Server) apiRemoveMember(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.removeMember(c.Context(), c.Household, domain.UserID(id))
}

type apiInvite struct {
	Email string `json:"email"`
}

func (s *Server) apiInvite(c *apiCall, in apiInvite) (nothing, error) {
	return nothing{}, s.invite(c.Context(), c.Actor, in.Email)
}

func (s *Server) apiRevokeInvitation(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Members.Revoke(c.Context(), c.Household.ID, id)
}

type apiAccount struct {
	apiUser
	Households  []apiMembership         `json:"households"`
	Invitations []apiReceivedInvitation `json:"invitations"`
}

type apiMembership struct {
	apiHousehold
	InUse bool `json:"in_use" doc:"The one that requests act for."`
}

type apiReceivedInvitation struct {
	ID        uuid.UUID `json:"id"`
	Household string    `json:"household" doc:"Its name."`
	InvitedBy string    `json:"invited_by" doc:"A member's address."`
	ExpiresAt time.Time `json:"expires_at"`
}

func (s *Server) apiAccount(c *apiCall, _ nothing) (apiAccount, error) {
	households, err := s.Users.Households(c.Context(), c.User.ID)
	if err != nil {
		return apiAccount{}, fmt.Errorf("listing a user's households: %w", err)
	}
	received, err := s.Users.Invitations(c.Context(), c.User.ID, s.Clock.Now())
	if err != nil {
		return apiAccount{}, fmt.Errorf("listing a user's invitations: %w", err)
	}
	out := apiAccount{apiUser: apiUser{ID: uuid.UUID(c.User.ID), Email: c.User.Email}}
	for _, h := range households {
		out.Households = append(out.Households, apiMembership{
			apiHousehold: apiHousehold{ID: uuid.UUID(h.HouseholdID), Name: h.Name}, InUse: h.InUse,
		})
	}
	for _, i := range received {
		out.Invitations = append(out.Invitations, apiReceivedInvitation{
			ID: i.ID, Household: i.HouseholdName, InvitedBy: i.InvitedBy, ExpiresAt: i.ExpiresAt,
		})
	}
	return out, nil
}

type apiUseHousehold struct {
	ID uuid.UUID `json:"id"`
}

func (s *Server) apiUseHousehold(c *apiCall, in apiUseHousehold) (nothing, error) {
	return nothing{}, s.Users.UseHousehold(c.Context(), c.User.ID, domain.HouseholdID(in.ID))
}

func (s *Server) apiAcceptInvitation(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Users.AcceptInvitation(c.Context(), c.User.ID, id, s.Clock.Now())
}

func (s *Server) apiDeclineInvitation(c *apiCall, _ nothing) (nothing, error) {
	id, err := c.uuid("id")
	if err != nil {
		return nothing{}, err
	}
	return nothing{}, s.Users.DeclineInvitation(c.Context(), c.User.ID, id)
}

func (s *Server) apiStartHousehold(c *apiCall, in newHousehold) (apiHousehold, error) {
	id, err := s.startHousehold(c.Context(), c.Actor, in)
	if err != nil {
		return apiHousehold{}, err
	}
	return apiHousehold{ID: uuid.UUID(id), Name: strings.TrimSpace(in.Name)}, nil
}

func (s *Server) apiSignOut(c *apiCall, _ nothing) (nothing, error) {
	s.endSession(c.Request)
	s.cookies.clear(c.w, sessionCookie)
	return nothing{}, nil
}

func (s *Server) apiSignOutEverywhere(c *apiCall, _ nothing) (nothing, error) {
	if err := s.Identity.SignOutEverywhere(c.Context(), c.User.ID); err != nil {
		return nothing{}, fmt.Errorf("signing out everywhere: %w", err)
	}
	s.cookies.clear(c.w, sessionCookie)
	return nothing{}, nil
}
