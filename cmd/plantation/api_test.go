package main

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/BartolottiLuca/plantation/internal/config"
	"github.com/BartolottiLuca/plantation/internal/domain"
)

const api = "/api/v1"

type reply struct {
	status int
	raw    string
	body   map[string]any
}

func (r reply) str(name string) string {
	s, _ := r.body[name].(string)
	return s
}

func (r reply) object(name string) map[string]any {
	o, _ := r.body[name].(map[string]any)
	return o
}

func (r reply) items() []map[string]any {
	list, _ := r.body["items"].([]any)
	out := make([]map[string]any, len(list))
	for i, item := range list {
		out[i], _ = item.(map[string]any)
	}
	return out
}

func callAPI(t *testing.T, client *http.Client, base, token, method, path, body string) reply {
	t.Helper()
	req, err := http.NewRequest(method, base+api+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := reply{status: res.StatusCode, raw: string(raw)}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out.body); err != nil {
			t.Fatalf("%s %s = %d, not JSON: %v\n%s", method, path, res.StatusCode, err, raw)
		}
	}
	return out
}

func (b *browser) api(method, path, body string, want int) reply {
	b.t.Helper()
	got := callAPI(b.t, b.http, b.url, "", method, path, body)
	if got.status != want {
		b.t.Fatalf("%s %s = %d, want %d\n%s", method, path, got.status, want, got.raw)
	}
	return got
}

func apiSpecies(name, scientific string) string {
	return fmt.Sprintf(`{"common_name":%q,"scientific_name":%q,"description":"","care_advice":"","substrate":"peat","kc":0.7,"mad":0.5,
		"dormant_months":[],"dormancy_factor":1,"min_temp_c":10,"frost_tender":false,"retired":false,
		"tasks":[{"slug":"feed","kind":"fertilize","label":"Feed","interval_days":30,"active_months":[]}]}`, name, scientific)
}

func apiPlant(name, species, room string) string {
	if room != "null" {
		room = `"` + room + `"`
	}
	return fmt.Sprintf(`{"name":%q,"species_id":%q,"location":"indoor","place":"","room_id":%s,"in_ground":false,"pot_diameter_cm":18,"f_exposure":1,"f_rain":0}`, name, species, room)
}

// TestPhase4Proof is the gate of phase 4 (ROADMAP): a household is run through the
// API alone, and what a script posts decides when a plant is watered.
func TestPhase4Proof(t *testing.T) {
	pool, _ := ownDatabase(t)
	app := startApp(t, pool, config.SignIn{Enabled: true, SignUpOpen: true})
	nobody := app.browser()
	nobody.api("GET", "/plants", "", http.StatusUnauthorized)
	if doc := nobody.api("GET", "/openapi.json", "", http.StatusOK); doc.str("openapi") != "3.1.0" {
		t.Errorf("the document = %.200s", doc.raw)
	}

	operator := app.browser()
	operator.signInByEmail(operatorEmail)
	if me := operator.api("GET", "/me", "", http.StatusOK); me.object("household")["id"] != domain.DefaultHouseholdID.String() || me.body["operator"] != true {
		t.Fatalf("me = %s", me.raw)
	}

	species := operator.api("POST", "/species", apiSpecies("Cheese plant", "Monstera deliciosa"), http.StatusCreated).str("id")
	operator.api("PUT", "/species/"+species, apiSpecies("Swiss cheese plant", "Monstera deliciosa"), http.StatusOK)
	if got := operator.api("GET", "/species/"+species, "", http.StatusOK); got.str("common_name") != "Swiss cheese plant" || got.str("slug") != "monstera-deliciosa" {
		t.Errorf("the changed species = %s", got.raw)
	}

	plant := operator.api("POST", "/plants", apiPlant("Fig", species, "null"), http.StatusCreated).str("id")
	path := "/plants/" + plant
	operator.api("PUT", path, apiPlant("Grandmother's fig", species, "null"), http.StatusOK)
	if got := operator.api("GET", "/plants", "", http.StatusOK).items(); len(got) != 1 || got[0]["name"] != "Grandmother's fig" {
		t.Errorf("plants = %v", got)
	}

	event := fmt.Sprintf(`{"id":%q,"task":"water","done_at":%q}`, uuid.NewString(), time.Now().AddDate(0, 0, -5).Format(time.RFC3339))
	first := operator.api("POST", path+"/events", event, http.StatusCreated)
	if again := operator.api("POST", path+"/events", event, http.StatusOK); again.raw != first.raw {
		t.Errorf("logged as %s, then %s", first.raw, again.raw)
	}
	other := operator.api("POST", path+"/events", fmt.Sprintf(`{"id":%q,"task":"feed"}`, uuid.NewString()), http.StatusCreated).str("id")
	for range 2 {
		operator.api("DELETE", path+"/events/"+other, "", http.StatusNoContent)
	}
	if got := operator.api("GET", path+"/events", "", http.StatusOK).items(); len(got) != 1 || got[0]["id"] != first.str("id") {
		t.Errorf("history = %v, want the one watering", got)
	}

	fed := func() bool {
		return strings.Contains(operator.api("GET", "/schedule?days=60", "", http.StatusOK).raw, `"slug":"feed"`)
	}
	if !fed() {
		t.Error("feeding is not on the schedule")
	}
	operator.api("PUT", path+"/tasks/feed", `{"enabled":false}`, http.StatusOK)
	if fed() {
		t.Error("feeding is switched off and still on the schedule")
	}
	operator.api("PUT", path+"/tasks/feed", `{"enabled":true}`, http.StatusOK)
	if !fed() {
		t.Error("feeding was switched on again and is not on the schedule")
	}

	was := operator.api("GET", "/settings", "", http.StatusOK)
	operator.api("PUT", "/settings", `{"timezone":"Pacific/Auckland","digest_hour":7,"latitude":-41.111,"longitude":172.222}`, http.StatusOK)
	if got := operator.api("GET", "/settings", "", http.StatusOK); got.str("timezone") != "Pacific/Auckland" || got.body["latitude"] != -41.111 {
		t.Errorf("settings = %s", got.raw)
	}
	operator.api("PUT", "/settings", fmt.Sprintf(`{"timezone":%q,"digest_hour":%v}`, was.str("timezone"), was.body["digest_hour"]), http.StatusOK)
	if got := operator.api("GET", "/settings", "", http.StatusOK); got.raw != was.raw {
		t.Errorf("settings = %s, want them as they were: %s", got.raw, was.raw)
	}

	room := operator.api("POST", "/rooms", `{"name":"Lounge","source":"posted"}`, http.StatusCreated).str("id")
	operator.api("PUT", "/rooms/"+room, `{"name":"Attic"}`, http.StatusOK)
	balance := func() map[string]any { return operator.api("GET", path, "", http.StatusOK).object("water_balance") }
	operator.api("PUT", path, apiPlant("Grandmother's fig", species, room), http.StatusOK)
	silent := balance()
	if silent["indoor_stale"] != true {
		t.Errorf("in a room with no readings: %v, want indoor_stale", silent)
	}
	token := operator.api("POST", "/tokens", `{"name":"Attic Pi"}`, http.StatusCreated)
	script := func(token, body string) reply {
		return callAPI(t, &http.Client{}, app.url, token, "POST", "/rooms/"+room+"/readings", body)
	}
	var readings []string
	for day := range 10 {
		readings = append(readings, fmt.Sprintf(`{"observed_at":%q,"temp_c":27.5,"humidity_pct":30}`, time.Now().AddDate(0, 0, -day).Format(time.RFC3339)))
	}
	batch := `{"readings":[` + strings.Join(readings, ",") + `]}`
	if got := script(token.str("token"), batch); got.status != http.StatusOK || got.body["kept"] != 10.0 {
		t.Fatalf("posting readings = %d %s", got.status, got.raw)
	}
	if got := script(token.str("token"), batch); got.status != http.StatusOK || got.body["kept"] != 0.0 {
		t.Errorf("posting them again = %d %s, want none kept", got.status, got.raw)
	}
	dry := balance()
	deficitBefore, _ := silent["deficit_mm"].(float64)
	if deficitAfter, _ := dry["deficit_mm"].(float64); dry["indoor_stale"] != false || deficitAfter <= deficitBefore {
		t.Errorf("after the script posted 27.5 °C at 30 %%: %v, before: %v, want a drier pot on fresh data", dry, silent)
	}

	stranger := app.browser()
	stranger.signInByEmail(strangerEmail)
	stranger.api("GET", "/plants", "", http.StatusForbidden)
	stranger.api("POST", "/households", `{"name":"Next door","timezone":"Europe/Rome"}`, http.StatusCreated)
	theirToken := stranger.api("POST", "/tokens", `{"name":"Next door's Pi"}`, http.StatusCreated).str("token")
	operator.api("POST", "/invitations", `{"email":"cousin@example.com"}`, http.StatusNoContent)
	invitation := strs(t, pool, `SELECT id::text FROM invitations`)[0]
	member := strs(t, pool, `SELECT id::text FROM users WHERE email = $1`, operatorEmail)[0]
	own := strs(t, pool, `INSERT INTO species (household_id, slug, common_name, scientific_name, kc, substrate, mad, base_interval_days,
			min_interval_days, max_interval_days, dormancy_factor, min_temp_c, frost_tender, care_advice, origin)
		VALUES ($1, 'ghost-orchid', 'Ghost orchid', 'Dendrophylax lindenii', 0.7, 'peat', 0.5, 7, 3, 21, 1, 10, true, '', 'manual')
		RETURNING id::text`, uuid.UUID(domain.DefaultHouseholdID))[0]

	ids := map[string]string{"plants": plant, "rooms": room, "tokens": token.str("id"), "species": own, "people": member, "invitations": invitation, "account": invitation}
	bodies := map[string]string{
		"PUT /plants/{id}":              apiPlant("Mine now", species, "null"),
		"PUT /plants/{id}/tasks/{slug}": `{"enabled":false}`,
		"POST /plants/{id}/events":      fmt.Sprintf(`{"id":%q,"task":"water"}`, uuid.NewString()),
		"PUT /species/{id}":             apiSpecies("Mine now", "Dendrophylax lindenii"),
		"PUT /rooms/{id}":               `{"name":"Mine now"}`,
		"POST /rooms/{id}/readings":     `{"readings":[{"temp_c":5,"humidity_pct":90}]}`,
	}
	secrets := append([]string{"Grandmother", "Attic", "Ghost", operatorEmail, "cousin@example.com", domain.DefaultHouseholdID.String(), first.str("id")},
		slices.Collect(maps.Values(ids))...)
	before := rowsOf(t, pool, domain.DefaultHouseholdID)
	tried := 0
	for _, pattern := range app.mux.patterns {
		method, path, ok := strings.Cut(pattern, " "+api)
		if !ok || strings.HasPrefix(path, "/account/session") {
			continue
		}
		kind, _, _ := strings.Cut(path[1:], "/")
		bearer := ""
		if strings.HasSuffix(path, "/readings") {
			bearer = theirToken
		}
		got := callAPI(t, stranger.http, app.url, bearer, method,
			strings.NewReplacer("{id}", ids[kind], "{event}", first.str("id"), "{slug}", "water").Replace(path), bodies[method+" "+path])
		if strings.Contains(path, "{id}") {
			tried++
			if got.status != http.StatusNotFound {
				t.Errorf("%s with the default household's id = %d, want 404\n%s", pattern, got.status, got.raw)
			}
		}
		for _, s := range secrets {
			if strings.Contains(got.raw, s) {
				t.Errorf("%s shows the stranger %q", pattern, s)
			}
		}
	}
	if tried < 16 {
		t.Errorf("only %d routes with an id were tried", tried)
	}
	if after := rowsOf(t, pool, domain.DefaultHouseholdID); !maps.EqualFunc(before, after, slices.Equal[[]string]) {
		t.Errorf("the stranger changed the default household:\nbefore %v\nafter  %v", before, after)
	}

	operator.api("DELETE", "/tokens/"+token.str("id"), "", http.StatusNoContent)
	if got := script(token.str("token"), batch); got.status != http.StatusUnauthorized {
		t.Errorf("a deleted token = %d, want 401", got.status)
	}
	operator.api("DELETE", "/rooms/"+room, "", http.StatusNoContent)
	if got := operator.api("GET", path, "", http.StatusOK); got.body["room_id"] != nil || got.object("water_balance")["indoor_stale"] != true {
		t.Errorf("after its room was deleted the plant is %s", got.raw)
	}
	if left := strs(t, pool, `SELECT count(*)::text FROM room_climate_samples`)[0]; left != "0" {
		t.Errorf("%s samples outlived their room", left)
	}
	operator.api("DELETE", path, "", http.StatusNoContent)
	operator.api("GET", path, "", http.StatusNotFound)
	operator.api("DELETE", "/account/session", "", http.StatusNoContent)
	operator.api("GET", "/me", "", http.StatusUnauthorized)
}
