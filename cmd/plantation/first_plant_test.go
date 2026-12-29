package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/BartolottiLuca/plantation/internal/config"
)

// TestPhase5Proof is the gate of phase 5 (ROADMAP): somebody who has just signed
// up adds a first plant and has a sound schedule for it, with no Tado, no key and
// nothing to describe.
func TestPhase5Proof(t *testing.T) {
	pool, _ := ownDatabase(t)
	app := startApp(t, pool, config.SignIn{Enabled: true, SignUpOpen: true})
	person := app.browser()
	person.signInByEmail(strangerEmail)
	person.submit("/welcome/household", url.Values{"name": {"Next door"}, "timezone": {"Europe/Rome"}})
	person.page("/plants", "No plants yet")

	spider := strs(t, pool, `SELECT id::text FROM species WHERE slug = 'chlorophytum-comosum'`)[0]
	person.page("/plants/new", `value="`+spider+`"`, "Spider plant", `href="/settings/rooms"`)
	person.page("/settings/rooms", "What is it like?", "Warm and dry, near a radiator")
	person.submit("/settings/rooms", url.Values{"name": {"Lounge"}, "source": {"preset"}, "like": {"23/35"}})
	room := strs(t, pool, `SELECT id::text FROM rooms`)[0]
	person.page("/plants/new?species="+spider, `value="`+spider+`" selected`, `value="`+room+`" selected`)

	form := plantForm("Spidey", uuid.MustParse(spider))
	form.Set("room_id", room)
	at := person.submit("/plants/new", form)
	id, _, _ := strings.Cut(strings.TrimPrefix(at, "/plants/"), "?")
	person.page("/plants/"+id, "Spidey")

	plant := "/plants/" + id
	person.api("POST", plant+"/events", fmt.Sprintf(`{"id":%q,"task":"water","done_at":%q}`,
		uuid.NewString(), time.Now().Add(-time.Hour).Format(time.RFC3339)), http.StatusCreated)
	nextWater := func() string {
		t.Helper()
		got := person.api("GET", plant, "", http.StatusOK)
		if balance := got.object("water_balance"); balance["mode"] != "water_balance" || balance["indoor_stale"] != false {
			t.Errorf("scheduled by %v, want the water balance on data that is not stale", balance)
		}
		tasks, _ := got.body["tasks"].([]any)
		for _, task := range tasks {
			if task, _ := task.(map[string]any); task["slug"] == "water" {
				due, _ := task["due_on"].(string)
				return due
			}
		}
		t.Fatalf("no watering in %s", got.raw)
		return ""
	}
	dry := nextWater()
	person.submit("/settings/rooms/"+room, url.Values{"name": {"Lounge"}, "temp_c": {"19"}, "humidity_pct": {"70"}})
	if humid := nextWater(); humid <= dry {
		t.Errorf("due %s in a dry room and %s in a humid one", dry, humid)
	}

	if n := strs(t, pool, `SELECT ((SELECT count(*) FROM tado_token WHERE state <> 'unlinked') + (SELECT count(*) FROM species_drafts)
		+ (SELECT count(*) FROM room_climate_samples) + (SELECT count(*) FROM species WHERE origin <> 'seed'))::text`)[0]; n != "0" {
		t.Errorf("%s rows of Tado, drafts, samples or species that are not curated: want none", n)
	}
}
