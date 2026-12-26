package web

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/google/uuid"
)

func invite(t *testing.T, ui *accountsUI, by, email string) uuid.UUID {
	t.Helper()
	assertRedirect(t, ui.post(t, by, "/settings/people/invite", url.Values{"email": {email}}), "/settings/people?invited=1")
	return ui.people.invited[len(ui.people.invited)-1].ID
}

func TestInvitingAPartner(t *testing.T) {
	ui := accounts(t, nil)
	id := invite(t, ui, operatorEmail, "  Partner@Example.com ")
	const partner = "partner@example.com"
	if got := ui.people.invitationsTo; len(got) != 1 || got[0] != partner {
		t.Errorf("invitation emails went to %v", got)
	}
	page := ui.get(t, operatorEmail, "/settings/people?invited=1")
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, "In Alpha", operatorEmail, partner, "Until 2026-09-30", "We have emailed them")
	assertNotContains(t, ui.get(t, memberEmail, "/settings/people"), partner)

	// Signing in alone does not join: saying yes does.
	ui.people.user(partner)
	assertRedirect(t, ui.get(t, partner, "/"), "/welcome")
	welcome := ui.get(t, partner, "/welcome")
	assertContains(t, welcome, "Alpha", "Invited by "+operatorEmail, "/invitations/"+id.String()+"/accept")
	assertNotContains(t, welcome, "Start a household", `aria-label="Main"`)

	assertStatus(t, ui.post(t, memberEmail, "/invitations/"+id.String()+"/accept", nil), http.StatusNotFound)
	assertRedirect(t, ui.post(t, partner, "/invitations/"+id.String()+"/accept", nil), "/")
	assertStatus(t, ui.get(t, partner, "/"), http.StatusOK)
	assertRedirect(t, ui.get(t, partner, "/welcome"), "/")
	assertStatus(t, ui.post(t, partner, "/invitations/"+id.String()+"/accept", nil), http.StatusNotFound)
	assertContains(t, ui.get(t, operatorEmail, "/settings/people"), partner, "Remove "+partner+" from Alpha?")
}

func TestInvitationsThatCannotBeSent(t *testing.T) {
	ui := accounts(t, nil)
	for name, tc := range map[string]struct {
		email  string
		status int
		says   string
	}{
		"not an address":   {"nope", http.StatusBadRequest, "Enter an email address"},
		"already a member": {operatorEmail, http.StatusConflict, "already a member"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := ui.post(t, operatorEmail, "/settings/people/invite", url.Values{"email": {tc.email}})
			assertStatus(t, rec, tc.status)
			assertContains(t, rec, tc.says, `value="`+tc.email+`"`)
		})
	}
	for range 10 {
		invite(t, ui, operatorEmail, uuid.NewString()+"@example.com")
	}
	rec := ui.post(t, operatorEmail, "/settings/people/invite", url.Values{"email": {strangerEmail}})
	assertStatus(t, rec, http.StatusConflict)
	assertContains(t, rec, "too many open invitations")
	if len(ui.people.invitationsTo) != 10 {
		t.Errorf("%d invitations were emailed, want 10", len(ui.people.invitationsTo))
	}
}

func TestInvitingWithoutEmailSaysToTellThem(t *testing.T) {
	ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.noEmail = true })
	invite(t, ui, operatorEmail, strangerEmail)
	page := ui.get(t, operatorEmail, "/settings/people?invited=1")
	assertContains(t, page, "Tell them")
	assertNotContains(t, page, "We have emailed them")
}

func TestWithdrawingAnInvitation(t *testing.T) {
	ui := accounts(t, nil)
	path := "/settings/people/invitations/" + invite(t, ui, operatorEmail, strangerEmail).String() + "/delete"
	assertStatus(t, ui.post(t, memberEmail, path, nil), http.StatusNotFound)
	assertRedirect(t, ui.post(t, operatorEmail, path, nil), "/settings/people")
	assertStatus(t, ui.post(t, operatorEmail, path, nil), http.StatusNotFound)
	assertNotContains(t, ui.get(t, operatorEmail, "/settings/people"), strangerEmail)
}

func TestRemovingPeople(t *testing.T) {
	ui := accounts(t, nil)
	remove := func(u domain.User) string { return "/settings/people/" + u.ID.String() + "/remove" }
	operator, member := ui.people.user(operatorEmail), ui.people.user(memberEmail)

	alone := ui.post(t, memberEmail, remove(member), nil)
	assertStatus(t, alone, http.StatusConflict)
	assertContains(t, alone, "The last person in a household cannot leave it")

	partner := ui.people.join("partner@example.com", hhA)
	assertStatus(t, ui.post(t, memberEmail, remove(partner), nil), http.StatusNotFound)
	assertRedirect(t, ui.post(t, operatorEmail, remove(partner), nil), "/settings/people")
	// They stay signed in, and see nothing of the household from the next request.
	assertRedirect(t, ui.get(t, partner.Email, "/plants"), "/welcome")

	ui.people.join(partner.Email, hhA)
	assertRedirect(t, ui.post(t, operatorEmail, remove(operator), nil), "/")
	assertRedirect(t, ui.get(t, operatorEmail, "/"), "/welcome")
}

func TestAccountShowsAndSwitchesHouseholds(t *testing.T) {
	ui := accounts(t, nil)
	ui.people.join(memberEmail, hhA)
	ui.people.join(memberEmail, hhB)
	id := invite(t, ui, operatorEmail, strangerEmail)
	page := ui.get(t, memberEmail, "/settings/account")
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, memberEmail, "Alpha", "Beta", "The one you are in now", `name="use" value="`+hhA.String()+`"`)
	assertNotContains(t, page, `name="use" value="`+hhB.String()+`"`, "You are invited")

	use := func(email, hh string) int {
		return ui.post(t, email, "/settings/account/household", url.Values{"use": {hh}}).Code
	}
	for _, hh := range []string{hhB.String(), uuid.NewString(), "", "nonsense"} {
		if got := use(operatorEmail, hh); got != http.StatusNotFound {
			t.Errorf("the operator switched to %q, not their household: %d", hh, got)
		}
	}
	if use(memberEmail, hhA.String()) != http.StatusSeeOther {
		t.Error("could not switch")
	}
	assertContains(t, ui.get(t, memberEmail, "/settings/people"), "In Alpha")

	// Somebody with a household answers an invitation to another on this page.
	ui.people.join(strangerEmail, hhB)
	assertContains(t, ui.get(t, strangerEmail, "/settings/account"), "You are invited", id.String())
	assertRedirect(t, ui.post(t, strangerEmail, "/invitations/"+id.String()+"/decline", nil), "/settings/account")
	assertNotContains(t, ui.get(t, strangerEmail, "/settings/account"), "You are invited")
}

func TestWithoutAHouseholdThereIsOnlyWelcome(t *testing.T) {
	ui := accounts(t, nil)
	ui.people.user(strangerEmail)
	open := map[string]bool{
		"GET /welcome": true, "POST /welcome/household": true, "POST /settings/account/sign-out-everywhere": true,
		"POST /invitations/{id}/accept": true, "POST /invitations/{id}/decline": true,
	}
	for _, pattern := range ui.mux.patterns {
		if open[pattern] || withoutSession[pattern] {
			continue
		}
		method, path := target(pattern)
		rec := ui.do(t, method, path, nil, ui.as(strangerEmail))
		if rec.Code != http.StatusSeeOther || location(t, rec) != "/welcome" {
			t.Errorf("%s = %d to %q, want /welcome", pattern, rec.Code, location(t, rec))
		}
	}
	page := ui.get(t, strangerEmail, "/welcome")
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, "Ask someone in the household", strangerEmail, "Sign out")
	assertNotContains(t, page, "Start a household")

	id := invite(t, ui, operatorEmail, strangerEmail)
	assertRedirect(t, ui.post(t, strangerEmail, "/invitations/"+id.String()+"/decline", nil), "/welcome")
}

func TestStartingAHousehold(t *testing.T) {
	form := url.Values{"name": {"Our flat"}, "timezone": {"Pacific/Auckland"}}
	closed := accounts(t, nil)
	closed.people.user(strangerEmail)
	assertStatus(t, closed.post(t, strangerEmail, "/welcome/household", form), http.StatusForbidden)

	ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.signUp = true })
	ui.people.user(strangerEmail)
	assertContains(t, ui.get(t, strangerEmail, "/welcome"), "Start a household")
	for name, tc := range map[string]struct{ field, value, says string }{
		"no name":      {"name", " ", "Give it a name"},
		"no timezone":  {"timezone", "", "timezone"},
		"bad timezone": {"timezone", "Mars/Olympus", "timezone"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := url.Values{"name": form["name"], "timezone": form["timezone"]}
			bad.Set(tc.field, tc.value)
			rec := ui.post(t, strangerEmail, "/welcome/household", bad)
			assertStatus(t, rec, http.StatusBadRequest)
			assertContains(t, rec, `class="error"`, tc.says)
		})
	}

	assertRedirect(t, ui.post(t, strangerEmail, "/welcome/household", form), "/")
	hh := ui.people.households[ui.people.using[ui.people.user(strangerEmail).ID]]
	if hh.Name != "Our flat" || hh.Settings.Zone.String() != "Pacific/Auckland" || hh.Settings.DigestHour != 9 || hh.Settings.Coordinates != nil {
		t.Errorf("started %+v", hh)
	}
	assertRedirect(t, ui.post(t, strangerEmail, "/welcome/household", form), "/")
	if len(ui.people.households) != 3 {
		t.Errorf("a second click started another household")
	}
}

func TestWhoseANewSpeciesIs(t *testing.T) {
	ui := accounts(t, func(_ *accountsUI, s *Server) { s.Drafter = &fakeDrafter{res: draftedResult(species.ConfidenceHigh)} })
	key := speciesKey(&hhB, "hoya-carnosa")

	for name, add := range map[string]func(t *testing.T, email string){
		"by hand": func(t *testing.T, email string) {
			assertStatus(t, ui.post(t, email, "/species/new", manualSpeciesForm()), http.StatusSeeOther)
		},
		"by draft": func(t *testing.T, email string) {
			path := location(t, ui.post(t, email, "/species/draft", askForm()))
			deadline := time.Now().Add(5 * time.Second)
			for ui.get(t, email, path).Code != http.StatusSeeOther {
				if time.Now().After(deadline) {
					t.Fatal("the draft was never saved")
				}
				time.Sleep(5 * time.Millisecond)
			}
		},
	} {
		t.Run("member "+name, func(t *testing.T) {
			delete(ui.db.species, key)
			add(t, memberEmail)
			sp, own := ui.db.species[key]
			if _, shared := ui.db.species["hoya-carnosa"]; !own || shared {
				t.Fatalf("private = %v, shared = %v, want it private to the member's household", own, shared)
			}

			edit := "/species/" + sp.ID.String() + "/edit"
			assertContains(t, ui.get(t, memberEmail, "/species"), edit, "Only in your household")
			assertContains(t, ui.get(t, memberEmail, "/plants/new"), sp.ID.String())
			assertStatus(t, ui.get(t, memberEmail, edit), http.StatusOK)

			assertNotContains(t, ui.get(t, operatorEmail, "/species"), sp.ID.String(), "Hoya", "Only in your household")
			assertNotContains(t, ui.get(t, operatorEmail, "/plants/new?species="+sp.ID.String()), sp.ID.String(), "Hoya")
			assertStatus(t, ui.get(t, operatorEmail, edit), http.StatusNotFound)
			assertStatus(t, ui.post(t, operatorEmail, edit, manualSpeciesForm()), http.StatusNotFound)
			plant := validPlantForm("Sneaky")
			plant.Set("species_id", sp.ID.String())
			assertStatus(t, ui.post(t, operatorEmail, "/plants/new", plant), http.StatusBadRequest)
		})
	}

	// The matcher would give the private species away, by offering it.
	ask := url.Values{"name": {"Hoya carnosa"}}
	assertContains(t, ui.post(t, memberEmail, "/species/draft", ask), "You may already have this")
	assertStatus(t, ui.post(t, operatorEmail, "/species/draft", ask), http.StatusSeeOther)
}

func TestTheOperatorsSpeciesAreShared(t *testing.T) {
	ui := accounts(t, nil)
	assertStatus(t, ui.post(t, operatorEmail, "/species/new", manualSpeciesForm()), http.StatusSeeOther)
	if _, ok := ui.db.species["hoya-carnosa"]; !ok {
		t.Fatal("it is not in the shared catalog")
	}
	assertContains(t, ui.get(t, memberEmail, "/species"), "Hoya")
	// The slug is taken for everybody, because everybody can see it.
	rec := ui.post(t, memberEmail, "/species/new", manualSpeciesForm())
	assertStatus(t, rec, http.StatusConflict)
	assertContains(t, rec, "See its numbers")
	assertNotContains(t, rec, "Edit it")
}

func TestOnlyTheOperatorChangesASharedSpecies(t *testing.T) {
	ui := accounts(t, nil)
	path := speciesEdit("monstera-deliciosa")
	page := ui.get(t, memberEmail, path)
	assertStatus(t, page, http.StatusOK)
	assertContains(t, page, "only the operator can change its numbers", "<fieldset class=\"read-only\" disabled>", "Swiss cheese plant")
	assertNotContains(t, page, `<button type="submit">Save</button>`, "Edit Swiss")

	form := bookkeeping(ui.get(t, operatorEmail, path))
	for k, v := range map[string]string{
		"common_name": "Renamed", "scientific_name": "Monstera deliciosa", "kc": "0.7", "mad": "0.5", "substrate": "peat",
		"base_interval_days": "7", "min_interval_days": "3", "max_interval_days": "21", "dormancy_factor": "1", "min_temp_c": "10",
	} {
		form.Set(k, v)
	}
	form.Del("household")
	assertStatus(t, ui.post(t, memberEmail, path, form), http.StatusForbidden)
	if got := ui.db.species["monstera-deliciosa"].CommonName; got != "Swiss cheese plant" {
		t.Errorf("a member renamed a shared species to %q", got)
	}
	assertStatus(t, ui.post(t, operatorEmail, path, form), http.StatusSeeOther)
	if got := ui.db.species["monstera-deliciosa"].CommonName; got != "Renamed" {
		t.Errorf("the operator's change was not saved: %q", got)
	}
}
