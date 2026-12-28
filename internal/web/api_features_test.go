package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/care"
	"github.com/BartolottiLuca/plantation/internal/climate"
	"github.com/BartolottiLuca/plantation/internal/climate/tado"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/species"
	"github.com/google/uuid"
)

func addBasil(t *testing.T, mux http.Handler, changes map[string]any) string {
	t.Helper()
	return callAPI(t, mux, nil, http.MethodPost, "/plants", with(t, basil(), changes)).want(t, http.StatusCreated, "").str("id")
}

func at(ago time.Duration) string { return testNow.Add(-ago).Format(time.RFC3339) }

func TestAPIPlants(t *testing.T) {
	s, db, mux := testUI(t, func(db *memDB, s *Server) { s.Tasks = newMemTasks(db) })
	room := s.Rooms.(*memRooms).add(hhA, "Hall", "")
	made := callAPI(t, mux, nil, http.MethodPost, "/plants", with(t, basil(), map[string]any{
		"room_id": room.ID.String(), "kc_override": 0.9, "last_watered": "2026-09-10",
	})).want(t, http.StatusCreated, "")
	id := made.str("id")
	for name, want := range map[string]any{
		"name": "Basil", "species_name": "Swiss cheese plant", "room_id": room.ID.String(), "pot_diameter_cm": 18.0,
		"kc_override": 0.9, "mad_override": nil, "in_ground": false,
	} {
		if made.body[name] != want {
			t.Errorf("%s = %v, want %v", name, made.body[name], want)
		}
	}
	if n := len(made.body["controls"].([]any)); n != 4 {
		t.Errorf("%d controls, want water and the species' three", n)
	}
	events := db.eventsOf(uuid.MustParse(id))
	if len(events) != 1 || events[0].Source != "api" || domain.TodayIn(events[0].DoneAt, time.UTC).String() != "2026-09-10" {
		t.Errorf("events = %+v, want the watering of 10 September", events)
	}

	// PUT replaces the whole: what it leaves out is gone.
	changed := callAPI(t, mux, nil, http.MethodPut, "/plants/"+id, `{"name":"Fig","species_id":"`+speciesID("monstera-deliciosa").String()+
		`","location":"outdoor","place":"","in_ground":true,"f_exposure":1.3,"f_rain":0.9}`).want(t, http.StatusOK, "")
	for name, want := range map[string]any{"name": "Fig", "room_id": nil, "pot_diameter_cm": nil, "kc_override": nil, "in_ground": true} {
		if changed.body[name] != want {
			t.Errorf("after PUT, %s = %v, want %v", name, changed.body[name], want)
		}
	}
	list := callAPI(t, mux, nil, http.MethodGet, "/plants", "").want(t, http.StatusOK, "").items()
	if len(list) != 1 || list[0]["name"] != "Fig" || list[0]["status"] == nil {
		t.Errorf("list = %v", list)
	}
	callAPI(t, mux, nil, http.MethodDelete, "/plants/"+id, "").want(t, http.StatusNoContent, "")
	callAPI(t, mux, nil, http.MethodGet, "/plants/"+id, "").want(t, http.StatusNotFound, "not_found")
	callAPI(t, mux, nil, http.MethodGet, "/plants/7", "").want(t, http.StatusNotFound, "not_found")
}

// The two faces of one rule: what the form refuses the API refuses, in the same words.
func TestThePlantFormAndTheAPIRefuseTheSame(t *testing.T) {
	_, _, mux := testUI(t, nil)
	for name, tc := range map[string]struct {
		field, form string
		api         any
		apiField    string
	}{
		"no name":           {"name", " ", " ", ""},
		"long name":         {"name", strings.Repeat("x", 201), strings.Repeat("x", 201), ""},
		"long place":        {"place", strings.Repeat("x", 201), strings.Repeat("x", 201), ""},
		"location":          {"location", "cellar", "cellar", ""},
		"exposure":          {"f_exposure", "1.1", 1.1, ""},
		"rain":              {"f_rain", "0.5", 0.5, ""},
		"small pot":         {"pot_diameter_cm", "3", 3, ""},
		"big pot":           {"pot_diameter_cm", "201", 201, ""},
		"ground indoors":    {"container", "ground", true, "in_ground"},
		"unknown species":   {"species_id", uuid.NewString(), uuid.NewString(), ""},
		"unknown room":      {"room_id", uuid.NewString(), uuid.NewString(), ""},
		"kc":                {"kc_override", "3", 3, ""},
		"mad":               {"mad_override", "0", 0, ""},
		"substrate":         {"substrate_override", "sand", "sand", ""},
		"base interval":     {"base_interval_days_override", "0", 0, ""},
		"max interval":      {"max_interval_days_override", "366", 366, ""},
		"watered tomorrow":  {"last_watered", "2026-09-17", "2026-09-17", ""},
		"watered long ago":  {"last_watered", "2025-09-01", "2025-09-01", ""},
		"negative interval": {"min_interval_days_override", "-1", -1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			field := tc.apiField
			if field == "" {
				field = tc.field
			}
			got := callAPI(t, mux, nil, http.MethodPost, "/plants", with(t, basil(), map[string]any{field: tc.api})).want(t, http.StatusUnprocessableEntity, "invalid")
			msg, _ := got.fields()[field].(string)
			if msg == "" || len(got.fields()) != 1 {
				t.Fatalf("fields = %v, want only %s", got.fields(), field)
			}
			form := validPlantForm("Basil")
			form.Set(tc.field, tc.form)
			page := doPOST(t, mux, "/plants/new", form)
			assertStatus(t, page, http.StatusBadRequest)
			// An unknown room cannot be shown by the form of a household without rooms.
			if tc.field != "room_id" {
				assertContains(t, page, msg)
			}
		})
	}
}

func TestCareEventsAreSafeToSendTwice(t *testing.T) {
	_, db, mux := testUI(t, nil)
	plant := addBasil(t, mux, nil)
	path := "/plants/" + plant + "/events"
	id := uuid.NewString()
	send := func(id, task, doneAt string) answer {
		body := fmt.Sprintf(`{"id":%q,"task":%q}`, id, task)
		if doneAt != "" {
			body = fmt.Sprintf(`{"id":%q,"task":%q,"done_at":%q}`, id, task, doneAt)
		}
		return callAPI(t, mux, nil, http.MethodPost, path, body)
	}
	first := send(id, "water", at(48*time.Hour)).want(t, http.StatusCreated, "")
	again := send(id, "water", at(time.Hour)).want(t, http.StatusOK, "")
	if first.str("done_at") != at(48*time.Hour) || again.str("done_at") != first.str("done_at") || again.str("id") != id {
		t.Errorf("first %v, again %v: want the stored event both times", first.body, again.body)
	}
	send(id, "prune", "").want(t, http.StatusConflict, "conflict")
	if n := len(db.eventsOf(uuid.MustParse(plant))); n != 1 {
		t.Fatalf("%d events, want 1", n)
	}

	for name, tc := range map[string]struct{ id, task, doneAt, field string }{
		"no id":        {uuid.Nil.String(), "water", "", "id"},
		"unknown task": {uuid.NewString(), "sing-to-it", "", "task"},
		"too old":      {uuid.NewString(), "water", at(366 * 24 * time.Hour), "done_at"},
		"in 6 minutes": {uuid.NewString(), "water", at(-6 * time.Minute), "done_at"},
	} {
		got := send(tc.id, tc.task, tc.doneAt).want(t, http.StatusUnprocessableEntity, "invalid")
		if got.fields()[tc.field] == nil {
			t.Errorf("%s: fields = %v", name, got.fields())
		}
	}
	if fast := send(uuid.NewString(), "prune", at(-4*time.Minute)).want(t, http.StatusCreated, ""); fast.str("done_at") != at(0) {
		t.Errorf("a fast clock's event is at %s, want now", fast.str("done_at"))
	}

	list := callAPI(t, mux, nil, http.MethodGet, path, "").want(t, http.StatusOK, "").items()
	if len(list) != 2 || list[0]["task"] != "prune" || list[1]["label"] != "Water" || list[1]["source"] != "api" {
		t.Errorf("history = %v, want prune then water", list)
	}
	for range 2 {
		callAPI(t, mux, nil, http.MethodDelete, path+"/"+id, "").want(t, http.StatusNoContent, "")
	}
	callAPI(t, mux, nil, http.MethodDelete, path+"/"+uuid.NewString(), "").want(t, http.StatusNotFound, "not_found")
	if late := send(id, "water", "").want(t, http.StatusOK, ""); late.body["undone_at"] == nil {
		t.Errorf("a retry that arrives after the undo = %v, want it still undone", late.body)
	}
	if left := callAPI(t, mux, nil, http.MethodGet, path, "").items(); len(left) != 1 {
		t.Errorf("history after undoing = %v", left)
	}
}

func TestAPISchedule(t *testing.T) {
	_, _, mux := testUI(t, func(db *memDB, s *Server) { s.Tasks = newMemTasks(db) })
	plant := addBasil(t, mux, nil)
	callAPI(t, mux, nil, http.MethodPost, "/plants/"+plant+"/events", `{"id":"`+uuid.NewString()+`","task":"prune","done_at":"`+at(100*24*time.Hour)+`"}`).want(t, http.StatusCreated, "")
	callAPI(t, mux, nil, http.MethodPost, "/plants/"+plant+"/events", `{"id":"`+uuid.NewString()+`","task":"fertilize","done_at":"`+at(10*24*time.Hour)+`"}`).want(t, http.StatusCreated, "")
	slugs := func(query string) string {
		got := callAPI(t, mux, nil, http.MethodGet, "/schedule"+query, "").want(t, http.StatusOK, "")
		if got.str("today") != "2026-09-16" {
			t.Errorf("today = %v", got.body["today"])
		}
		var out []string
		for _, task := range got.items() {
			out = append(out, task["slug"].(string)+" "+task["status"].(string))
		}
		return strings.Join(out, ", ")
	}
	if got := slugs(""); !strings.HasPrefix(got, "prune overdue") || strings.Contains(got, "fertilize") {
		t.Errorf("a week ahead = %s, want the overdue pruning first and no feeding, which is 20 days off", got)
	}
	if got := slugs("?days=30"); !strings.HasPrefix(got, "prune overdue") || !strings.HasSuffix(got, "fertilize upcoming") {
		t.Errorf("30 days ahead = %s", got)
	}
	for _, q := range []string{"?days=61", "?days=-1", "?days=soon"} {
		if got := callAPI(t, mux, nil, http.MethodGet, "/schedule"+q, "").want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["days"] == nil {
			t.Errorf("%s: fields = %v", q, got.fields())
		}
	}

	task := "/plants/" + plant + "/tasks/prune"
	off := callAPI(t, mux, nil, http.MethodPut, task, `{"enabled":false}`).want(t, http.StatusOK, "")
	if off.body["enabled"] != false || off.body["active"] != false || off.body["species_interval_days"] != 90.0 {
		t.Errorf("control = %v", off.body)
	}
	if got := slugs(""); strings.Contains(got, "prune") {
		t.Errorf("after turning pruning off: %s", got)
	}
	snoozed := callAPI(t, mux, nil, http.MethodPut, task, `{"enabled":true,"interval_days":10,"snooze_until":"2026-10-01"}`).want(t, http.StatusOK, "")
	if snoozed.body["interval_days"] != 10.0 || snoozed.body["snooze_until"] != "2026-10-01" || snoozed.body["active"] != false {
		t.Errorf("control = %v", snoozed.body)
	}
	if got := callAPI(t, mux, nil, http.MethodPut, task, `{"enabled":true,"interval_days":0}`).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["interval_days"] == nil {
		t.Errorf("fields = %v", got.fields())
	}
	callAPI(t, mux, nil, http.MethodPut, "/plants/"+plant+"/tasks/sing", `{"enabled":true}`).want(t, http.StatusNotFound, "not_found")
}

func TestATaskThePlantDoesNotHaveIsNotSaved(t *testing.T) {
	_, _, mux := testUI(t, func(db *memDB, s *Server) { s.Tasks = newMemTasks(db) })
	species := callAPI(t, mux, nil, http.MethodPost, "/species", with(t, ghostOrchid, map[string]any{"tasks": []any{map[string]any{
		"slug": "mulch", "kind": "mulch", "label": "Mulch", "interval_days": 365, "active_months": []any{}, "only_in": "outdoor",
	}}})).want(t, http.StatusCreated, "").str("id")
	plant := "/plants/" + addBasil(t, mux, map[string]any{"species_id": species})
	callAPI(t, mux, nil, http.MethodPut, plant+"/tasks/mulch", `{"enabled":false}`).want(t, http.StatusNotFound, "not_found")

	moved := callAPI(t, mux, nil, http.MethodPut, plant, with(t, basil(), map[string]any{"species_id": species, "location": "outdoor"})).want(t, http.StatusOK, "")
	controls, _ := moved.body["controls"].([]any)
	if len(controls) != 2 || controls[1].(map[string]any)["enabled"] != true {
		t.Errorf("controls = %v, want mulching on: the change to it was refused", controls)
	}
}

func TestAPISpecies(t *testing.T) {
	ui := accounts(t, nil)
	member, operator := ui.as(memberEmail), ui.as(operatorEmail)
	add := func(who http.Header, body string) answer {
		return callAPI(t, ui.mux, who, http.MethodPost, "/species", body)
	}
	made := add(member, ghostOrchid).want(t, http.StatusCreated, "")
	base, _ := made.body["base_interval_days"].(float64)
	if made.str("slug") != "dendrophylax-lindenii" || base == 0 || made.body["shared"] != false || made.body["origin"] != "manual" {
		t.Errorf("made = %v, want the household's own, its intervals worked out", made.body)
	}
	add(member, ghostOrchid).want(t, http.StatusConflict, "conflict")
	if shared := add(operator, ghostOrchid).want(t, http.StatusCreated, ""); shared.body["shared"] != true {
		t.Errorf("the operator's = %v, want it shared", shared.body)
	}

	for name, tc := range map[string]struct {
		changes map[string]any
		fields  []string
	}{
		"one interval of three": {map[string]any{"base_interval_days": 9}, []string{"min_interval_days", "max_interval_days"}},
		"kc":                    {map[string]any{"kc": 9}, []string{"kc"}},
		"endless interval":      {map[string]any{"base_interval_days": base, "min_interval_days": base - 1, "max_interval_days": 3000000000}, []string{"max_interval_days"}},
		"long slug":             {map[string]any{"slug": strings.Repeat("x", 201)}, []string{"slug"}},
		"long name":             {map[string]any{"common_name": strings.Repeat("x", 201)}, []string{"common_name"}},
		"watering as a task": {map[string]any{"tasks": []any{map[string]any{
			"slug": "wet", "kind": "water", "label": "Wet", "interval_days": 3, "active_months": []any{},
		}}}, []string{"tasks[0].kind"}},
	} {
		got := add(member, with(t, ghostOrchid, tc.changes)).want(t, http.StatusUnprocessableEntity, "invalid")
		for _, f := range tc.fields {
			if got.fields()[f] == nil {
				t.Errorf("%s: fields = %v, want %s", name, got.fields(), f)
			}
		}
		if len(got.fields()) != len(tc.fields) {
			t.Errorf("%s: fields = %v, want only %v", name, got.fields(), tc.fields)
		}
	}

	months := add(member, with(t, ghostOrchid, map[string]any{"dormant_months": []any{13, 14, 13}})).want(t, http.StatusUnprocessableEntity, "invalid")
	if said, _ := months.fields()["dormant_months"].(string); !strings.Contains(said, "entry 13") || !strings.Contains(said, "entry 14") {
		t.Errorf("dormant_months: %q, want both months named", said)
	}

	own := "/species/" + made.str("id")
	changed := callAPI(t, ui.mux, member, http.MethodPut, own, with(t, ghostOrchid, map[string]any{"common_name": "Palm polly", "scientific_name": "Other name", "retired": true})).want(t, http.StatusOK, "")
	if changed.str("common_name") != "Palm polly" || changed.str("slug") != "dendrophylax-lindenii" || changed.body["retired"] != true {
		t.Errorf("changed = %v, want its slug kept", changed.body)
	}
	callAPI(t, ui.mux, member, http.MethodPut, "/species/"+speciesID("monstera-deliciosa").String(), ghostOrchid).want(t, http.StatusForbidden, "forbidden")
	for _, sp := range callAPI(t, ui.mux, member, http.MethodGet, "/species", "").want(t, http.StatusOK, "").items() {
		if (sp["shared"] == true) == (sp["may_change"] == true) {
			t.Errorf("a member sees %v as shared %v, may_change %v", sp["slug"], sp["shared"], sp["may_change"])
		}
	}
}

func settledDraft(t *testing.T, mux http.Handler, id string) answer {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := callAPI(t, mux, nil, http.MethodGet, "/species/drafts/"+id, "").want(t, http.StatusOK, "")
		if got.str("state") != "pending" {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatal("still pending after 5s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAPIDrafts(t *testing.T) {
	_, _, off := testUI(t, nil)
	callAPI(t, off, nil, http.MethodPost, "/species/drafts", `{"name":"Hoya"}`).want(t, http.StatusServiceUnavailable, "unavailable")

	drafter := &fakeDrafter{res: draftedResult(species.ConfidenceLow), gate: make(chan struct{})}
	_, _, mux := speciesUI(t, drafter)
	start := func(body string) answer { return callAPI(t, mux, nil, http.MethodPost, "/species/drafts", body) }
	matched := start(`{"name":"monstera"}`).want(t, http.StatusOK, "")
	if matched.str("state") != "matched" || len(matched.body["matches"].([]any)) != 1 || drafter.callCount() != 0 {
		t.Errorf("a name that is here already = %v", matched.body)
	}
	pending := start(`{"name":"wax plant","notes":"from a market"}`).want(t, http.StatusAccepted, "")
	if got := callAPI(t, mux, nil, http.MethodGet, "/species/drafts/"+pending.str("id"), ""); got.str("state") != "pending" {
		t.Errorf("before the model answers = %v", got.body)
	}
	close(drafter.gate)
	review := settledDraft(t, mux, pending.str("id"))
	proposal, _ := review.body["proposal"].(map[string]any)
	if review.str("state") != "needs_review" || proposal["slug"] != "hoya-carnosa" || proposal["confidence"] != "low" || proposal["alternatives"].([]any)[0] != "Hoya kerrii" {
		t.Fatalf("an unsure draft = %v", review.body)
	}
	kept := map[string]any{"draft_id": pending.str("id"), "retired": false}
	for _, name := range []string{"identified_as", "confidence", "alternatives", "reasoning", "model", "problems", "existing"} {
		delete(proposal, name)
	}
	for k, v := range proposal {
		kept[k] = v
	}
	saved := callAPI(t, mux, nil, http.MethodPost, "/species", with(t, `{}`, kept)).want(t, http.StatusCreated, "")
	if saved.body["origin"] != "ai" || saved.body["ai_model"] != "gpt-6-astra" {
		t.Errorf("saved = %v, want it to say a model chose its numbers", saved.body)
	}

	drafter.res = draftedResult(species.ConfidenceHigh)
	if got := settledDraft(t, mux, start(`{"name":"wax plant","anyway":true}`).want(t, http.StatusAccepted, "").str("id")); got.str("state") != "exists" || got.body["species"] == nil {
		t.Errorf("a draft of one that is there = %v", got.body)
	}
	drafter.err = species.ErrNoQuota
	if got := settledDraft(t, mux, start(`{"name":"fern"}`).str("id")); got.str("state") != "failed" || !strings.Contains(got.str("message"), "credit") {
		t.Errorf("a failed draft = %v", got.body)
	}
	if got := start(`{"name":" ","label_text":"x"}`).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["name"] == nil {
		t.Errorf("fields = %v", got.fields())
	}
	if got := start(`{"name":"x","label_text":"`+strings.Repeat("x", 5000)+`"}`).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["label_text"] == nil {
		t.Errorf("fields = %v", got.fields())
	}
	for range draftsPerHour - 3 {
		start(`{"name":"fern"}`).want(t, http.StatusAccepted, "")
	}
	start(`{"name":"fern"}`).want(t, http.StatusTooManyRequests, "rate_limited")
	callAPI(t, mux, nil, http.MethodGet, "/species/drafts/0123", "").want(t, http.StatusNotFound, "not_found")
}

func TestPostedReadings(t *testing.T) {
	logs := captureLogs(t)
	ui := accounts(t, nil)
	operator := ui.as(operatorEmail)
	room := callAPI(t, ui.mux, operator, http.MethodPost, "/rooms", `{"name":"Shed","source":"posted"}`).want(t, http.StatusCreated, "").str("id")
	made := callAPI(t, ui.mux, operator, http.MethodPost, "/tokens", `{"name":"Pi"}`).want(t, http.StatusCreated, "")
	token := made.str("token")
	script := http.Header{"Authorization": {"Bearer " + token}}
	post := func(room, body string) answer {
		return callAPI(t, ui.mux, script, http.MethodPost, "/rooms/"+room+"/readings", body)
	}
	reading := func(ago time.Duration, temp float64) string {
		return fmt.Sprintf(`{"observed_at":%q,"temp_c":%g,"humidity_pct":50}`, at(ago), temp)
	}

	body := `{"readings":[` + strings.Join([]string{reading(20*time.Minute, 20), reading(19*time.Minute, 30), reading(10*time.Minute, 21), reading(5*time.Minute, 90)}, ",") + `]}`
	if got := post(room, body).want(t, http.StatusOK, ""); got.body["kept"] != 2.0 || got.body["faults"] != 1.0 {
		t.Errorf("first = %v, want 2 kept: one is of the same 5 minutes and one is a fault", got.body)
	}
	if got := post(room, body).want(t, http.StatusOK, ""); got.body["kept"] != 0.0 {
		t.Errorf("sent again = %v, want none kept", got.body)
	}
	if got := post(room, `{"readings":[{"temp_c":22.5,"humidity_pct":48}]}`).want(t, http.StatusOK, ""); got.body["kept"] != 1.0 {
		t.Errorf("a reading without a time = %v", got.body)
	}
	rooms := callAPI(t, ui.mux, operator, http.MethodGet, "/rooms", "").items()
	if latest := rooms[0]["latest"].(map[string]any); latest["temp_c"] != 22.5 || latest["observed_at"] != at(0) {
		t.Errorf("latest = %v", latest)
	}
	if got := callAPI(t, ui.mux, operator, http.MethodGet, "/tokens", "").items(); got[0]["last_used_at"] == nil || got[0]["token"] != nil {
		t.Errorf("tokens = %v", got)
	}

	before := len(ui.rooms.samples[uuid.MustParse(room)])
	for name, tc := range map[string]struct{ body, field string }{
		"in 6 minutes": {`{"readings":[` + reading(30*time.Minute, 20) + `,` + reading(-6*time.Minute, 20) + `]}`, "readings[1].observed_at"},
		"15 days ago":  {`{"readings":[` + reading(15*24*time.Hour, 20) + `]}`, "readings[0].observed_at"},
		"none":         {`{"readings":[]}`, "readings"},
		"501":          {`{"readings":[` + strings.TrimSuffix(strings.Repeat(reading(time.Hour, 20)+",", 501), ",") + `]}`, "readings"},
		"no humidity":  {`{"readings":[{"temp_c":20}]}`, "readings[0].humidity_pct"},
	} {
		if got := post(room, tc.body).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()[tc.field] == nil {
			t.Errorf("%s: fields = %v, want %s", name, got.fields(), tc.field)
		}
	}
	if after := len(ui.rooms.samples[uuid.MustParse(room)]); after != before {
		t.Errorf("a refused request stored %d readings", after-before)
	}

	tado := ui.rooms.add(hhA, "Kitchen", "7")
	post(tado.ID.String(), apiBodies()["postReadings"]).want(t, http.StatusConflict, "conflict")
	stated := callAPI(t, ui.mux, operator, http.MethodPost, "/rooms", `{"name":"Bath","source":"preset","preset":{"temp_c":22,"humidity_pct":65}}`).want(t, http.StatusCreated, "").str("id")
	post(stated, apiBodies()["postReadings"]).want(t, http.StatusConflict, "conflict")
	theirs := ui.rooms.add(hhB, "Attic", "")
	post(theirs.ID.String(), apiBodies()["postReadings"]).want(t, http.StatusNotFound, "not_found")

	for _, r := range apiRoutes() {
		if r.Who != forScript && r.Who != forAnyone {
			callAPI(t, ui.mux, script, r.method(), pathFor(r, room), bodyFor(t, r)).want(t, http.StatusUnauthorized, "signed_out")
		}
	}
	callAPI(t, ui.mux, operator, http.MethodPost, "/rooms/"+room+"/readings", apiBodies()["postReadings"]).want(t, http.StatusUnauthorized, "signed_out")
	callAPI(t, ui.mux, operator, http.MethodDelete, "/tokens/"+made.str("id"), "").want(t, http.StatusNoContent, "")
	post(room, apiBodies()["postReadings"]).want(t, http.StatusUnauthorized, "signed_out")
	if strings.Contains(logs.String(), token) {
		t.Error("the token was logged")
	}
}

func TestAPIRooms(t *testing.T) {
	_, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.TadoRooms = roomsByHousehold{hhA: {{RoomID: "7", Name: "Kitchen"}, {RoomID: "8", Name: "Studio"}}}
	})
	kitchen := callAPI(t, mux, nil, http.MethodPost, "/rooms", `{"name":"Kitchen","source":"tado","tado_room_id":"7"}`).want(t, http.StatusCreated, "")
	callAPI(t, mux, nil, http.MethodPost, "/rooms", `{"name":"Kitchen","source":"posted"}`).want(t, http.StatusConflict, "conflict")
	if got := callAPI(t, mux, nil, http.MethodPost, "/rooms", `{"name":"","source":"guess"}`).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["name"] == nil || got.fields()["source"] == nil {
		t.Errorf("fields = %v", got.fields())
	}
	fromTado := callAPI(t, mux, nil, http.MethodGet, "/tado/rooms", "").want(t, http.StatusOK, "").items()
	if len(fromTado) != 2 || fromTado[0]["room_id"] != kitchen.str("id") || fromTado[1]["room_id"] != nil {
		t.Errorf("tado's rooms = %v", fromTado)
	}
	path := "/rooms/" + kitchen.str("id")
	if got := callAPI(t, mux, nil, http.MethodPut, path, `{"name":"Galley"}`).want(t, http.StatusOK, ""); got.str("name") != "Galley" || got.str("tado_room_id") != "7" {
		t.Errorf("renamed = %v", got.body)
	}
	callAPI(t, mux, nil, http.MethodDelete, path, "").want(t, http.StatusNoContent, "")
	callAPI(t, mux, nil, http.MethodDelete, path, "").want(t, http.StatusNotFound, "not_found")
}

func TestAPISettings(t *testing.T) {
	households := memHouseholds{hhA: {Zone: time.UTC, DigestHour: 9}}
	targets := memTargets{}
	var sent []domain.HouseholdID
	_, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.Actor, s.Settings, s.Targets, s.Notifier = households.resolve, households, targets, fakeNotifier{sent: &sent}
	})
	callAPI(t, mux, nil, http.MethodPost, "/settings/test-notification", "").want(t, http.StatusConflict, "conflict")
	callAPI(t, mux, nil, http.MethodPut, "/settings/webhook", `{"url":"`+secretWebhook+`"}`).want(t, http.StatusNoContent, "")
	if targets[hhA] != secretWebhook {
		t.Errorf("webhook = %q", targets[hhA])
	}
	if got := callAPI(t, mux, nil, http.MethodPut, "/settings/webhook", `{"url":"https://example.com/hook"}`).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["url"] == nil {
		t.Errorf("fields = %v", got.fields())
	}
	if got := callAPI(t, mux, nil, http.MethodPost, "/settings/test-notification", "").want(t, http.StatusOK, ""); got.body["sent"] != true || len(sent) != 1 {
		t.Errorf("test notification = %v, sent to %v", got.body, sent)
	}

	saved := callAPI(t, mux, nil, http.MethodPut, "/settings", `{"timezone":"Pacific/Auckland","digest_hour":7,"latitude":-41.5,"longitude":172.25}`).want(t, http.StatusOK, "")
	read := callAPI(t, mux, nil, http.MethodGet, "/settings", "").want(t, http.StatusOK, "")
	for name, want := range map[string]any{"timezone": "Pacific/Auckland", "digest_hour": 7.0, "latitude": -41.5, "longitude": 172.25, "has_webhook": true} {
		if saved.body[name] != want || read.body[name] != want {
			t.Errorf("%s = %v then %v, want %v", name, saved.body[name], read.body[name], want)
		}
	}
	if strings.Contains(read.Body.String(), "webhooks/") {
		t.Error("the settings show the webhook")
	}
	for body, field := range map[string]string{
		`{"timezone":"","digest_hour":7}`:                                   "timezone",
		`{"timezone":"Local","digest_hour":7}`:                              "timezone",
		`{"timezone":"UTC","digest_hour":24}`:                               "digest_hour",
		`{"timezone":"UTC","digest_hour":7,"latitude":1}`:                   "longitude",
		`{"timezone":"UTC","digest_hour":7,"longitude":1}`:                  "latitude",
		`{"timezone":"UTC","digest_hour":7,"latitude":91,"longitude":1}`:    "latitude",
		`{"timezone":"UTC","digest_hour":7,"latitude":1,"longitude":180.5}`: "longitude",
	} {
		if got := callAPI(t, mux, nil, http.MethodPut, "/settings", body).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()[field] == nil || len(got.fields()) != 1 {
			t.Errorf("%s: fields = %v, want only %s", body, got.fields(), field)
		}
	}
	callAPI(t, mux, nil, http.MethodDelete, "/settings/webhook", "").want(t, http.StatusNoContent, "")
	if got := callAPI(t, mux, nil, http.MethodGet, "/settings", ""); got.body["has_webhook"] != false {
		t.Errorf("after removing it: %v", got.body)
	}
}

func TestAPITado(t *testing.T) {
	_, _, off := testUI(t, nil)
	for _, r := range []struct{ method, path string }{{"GET", "/tado"}, {"POST", "/tado/link"}, {"GET", "/tado/rooms"}} {
		callAPI(t, off, nil, r.method, r.path, "").want(t, http.StatusServiceUnavailable, "unavailable")
	}
	release := make(chan struct{})
	fake := &fakeTado{waitFn: func(context.Context, domain.HouseholdID, tado.DeviceCode) error { <-release; return nil }}
	s, _, mux := testUI(t, func(_ *memDB, s *Server) { s.Tado = fake })
	if got := callAPI(t, mux, nil, http.MethodGet, "/tado", "").want(t, http.StatusOK, ""); got.str("state") != climate.StateUnlinked || got.body["link"] != nil {
		t.Errorf("unlinked = %v", got.body)
	}
	link := callAPI(t, mux, nil, http.MethodPost, "/tado/link", "").want(t, http.StatusOK, "").body["link"].(map[string]any)
	if link["phase"] != flowWaiting || link["user_code"] != "WDJB-MJHT" || link["verification_uri"] != tadoDeviceLoginURL {
		t.Errorf("link = %v", link)
	}
	close(release)
	waitPhase(t, s, hhA, flowLinked)
	if got := callAPI(t, mux, nil, http.MethodGet, "/tado", ""); got.str("state") != climate.StateLinked {
		t.Errorf("linked = %v", got.body)
	}
}

func TestAPIDiagnostics(t *testing.T) {
	fetched := testNow.Add(-3 * time.Hour)
	where := domain.HouseholdSettings{Zone: time.UTC, Coordinates: &domain.Coordinates{Lat: 12.345, Lon: 67.89}}
	_, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.Actor = memHouseholds{hhA: where}.resolve
		s.WeatherAge, s.Weather = fakeWeatherAge{at: fetched}, fakeWeather{series: care.EnvSeries{}}
		s.Scheduler = fakeSched{hold: true, tick: testNow}
		s.Tado = &fakeTado{status: climate.LinkStatus{State: climate.StateLinked, RefreshObtainedAt: testNow.Add(-22 * 24 * time.Hour)}}
		s.Notifier = fakeNotifier{}
		s.LastNotifications = func(context.Context, domain.HouseholdID) (NotificationSnapshot, error) {
			return NotificationSnapshot{LastStatus: "failed", LastAt: testNow, SkippedThisWeek: 2, Failed: []FailedNotification{
				{DedupeKey: "digest:2026-09-16", LastError: "POST " + secretWebhook + ": 404"},
			}}, nil
		}
	})
	got := callAPI(t, mux, nil, http.MethodGet, "/diagnostics", "").want(t, http.StatusOK, "")
	part := func(name string) map[string]any { return got.body[name].(map[string]any) }
	for _, c := range []struct {
		part, name string
		want       any
	}{
		{"weather", "last_fetched_at", fetched.Format(time.RFC3339)}, {"weather", "stale", false}, {"weather", "available", true},
		{"tado", "state", "linked"}, {"tado", "relink_soon", true}, {"tado", "access_expires_at", nil},
		{"scheduler", "holds_lock", true}, {"scheduler", "ticked_at", at(0)},
		{"notifications", "last_status", "failed"}, {"notifications", "skipped_this_week", 2.0}, {"notifications", "has_webhook", true},
	} {
		if v := part(c.part)[c.name]; v != c.want {
			t.Errorf("%s.%s = %v, want %v", c.part, c.name, v, c.want)
		}
	}
	for _, secret := range []string{"/webhooks/", "12.345", "67.89"} {
		if strings.Contains(got.Body.String(), secret) {
			t.Errorf("diagnostics show %q", secret)
		}
	}
}

func TestAPIPeopleAndAccount(t *testing.T) {
	logs := captureLogs(t)
	ui := accounts(t, nil)
	operator, member := ui.as(operatorEmail), ui.as(memberEmail)
	callAPI(t, ui.mux, operator, http.MethodPost, "/invitations", `{"email":" `+strings.ToUpper(memberEmail)+` "}`).want(t, http.StatusNoContent, "")
	if got := ui.people.invitationsTo; len(got) != 1 || got[0] != memberEmail {
		t.Errorf("invitation emails went to %v", got)
	}
	callAPI(t, ui.mux, operator, http.MethodPost, "/invitations", `{"email":"nobody"}`).want(t, http.StatusUnprocessableEntity, "invalid")
	callAPI(t, ui.mux, operator, http.MethodPost, "/invitations", `{"email":"`+operatorEmail+`"}`).want(t, http.StatusConflict, "conflict")

	people := callAPI(t, ui.mux, operator, http.MethodGet, "/people", "").want(t, http.StatusOK, "")
	members, open := people.body["members"].([]any), people.body["invitations"].([]any)
	if len(members) != 1 || members[0].(map[string]any)["you"] != true || len(open) != 1 || open[0].(map[string]any)["email"] != memberEmail {
		t.Fatalf("people = %v", people.body)
	}
	id := open[0].(map[string]any)["id"].(string)
	callAPI(t, ui.mux, operator, http.MethodDelete, "/people/"+members[0].(map[string]any)["id"].(string), "").want(t, http.StatusConflict, "conflict")

	callAPI(t, ui.mux, operator, http.MethodPost, "/account/invitations/"+id+"/accept", "").want(t, http.StatusNotFound, "not_found")
	callAPI(t, ui.mux, member, http.MethodPost, "/account/invitations/"+id+"/accept", "").want(t, http.StatusNoContent, "")
	me := func() any {
		return callAPI(t, ui.mux, member, http.MethodGet, "/me", "").want(t, http.StatusOK, "").body["household"].(map[string]any)["id"]
	}
	if me() != hhA.String() {
		t.Errorf("after accepting, requests act for %v", me())
	}
	callAPI(t, ui.mux, member, http.MethodPut, "/account/household", `{"id":"`+hhB.String()+`"}`).want(t, http.StatusNoContent, "")
	if me() != hhB.String() {
		t.Errorf("after switching back, requests act for %v", me())
	}
	callAPI(t, ui.mux, member, http.MethodPut, "/account/household", `{"id":"`+uuid.NewString()+`"}`).want(t, http.StatusNotFound, "not_found")
	if n := len(callAPI(t, ui.mux, member, http.MethodGet, "/account", "").body["households"].([]any)); n != 2 {
		t.Errorf("%d households, want 2", n)
	}

	second := invite(t, ui, operatorEmail, "cousin@example.com").String()
	callAPI(t, ui.mux, member, http.MethodDelete, "/account/invitations/"+second, "").want(t, http.StatusNotFound, "not_found")
	callAPI(t, ui.mux, operator, http.MethodDelete, "/invitations/"+second, "").want(t, http.StatusNoContent, "")

	out := callAPI(t, ui.mux, member, http.MethodDelete, "/account/session", "").want(t, http.StatusNoContent, "")
	if c := cookieNamed(out.ResponseRecorder, "__Host-session"); c == nil || c.MaxAge >= 0 || ui.people.sessions[memberEmail] {
		t.Errorf("signing out left the cookie %v and the session %v", c, ui.people.sessions[memberEmail])
	}
	callAPI(t, ui.mux, ui.as(memberEmail), http.MethodDelete, "/account/sessions", "").want(t, http.StatusNoContent, "")
	if ui.people.sessions[memberEmail] {
		t.Error("signing out everywhere left the session")
	}
	if strings.Contains(logs.String(), "@") {
		t.Errorf("an address was logged: %s", logs)
	}
}
