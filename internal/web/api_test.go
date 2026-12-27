package web

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

// answer is what the API said, read as any client reads it.
type answer struct {
	*httptest.ResponseRecorder
	body map[string]any
}

func (a answer) code() string {
	e, _ := a.body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func (a answer) fields() map[string]any {
	e, _ := a.body["error"].(map[string]any)
	fields, _ := e["fields"].(map[string]any)
	return fields
}

func (a answer) items() []map[string]any {
	list, _ := a.body["items"].([]any)
	out := make([]map[string]any, len(list))
	for i, item := range list {
		out[i] = item.(map[string]any)
	}
	return out
}

func (a answer) str(name string) string {
	s, _ := a.body[name].(string)
	return s
}

func callAPI(t *testing.T, h http.Handler, hdr http.Header, method, path, body string) answer {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, apiPrefix+path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range hdr {
		req.Header[k] = vs
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	out := answer{ResponseRecorder: rec}
	if rec.Body.Len() > 0 {
		if got := rec.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("%s %s = %d as %q, want JSON:\n%s", method, path, rec.Code, got, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out.body); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, path, err, rec.Body)
		}
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("%s %s: Cache-Control = %q", method, path, got)
	}
	return out
}

func (a answer) want(t *testing.T, status int, code string) answer {
	t.Helper()
	if a.Code != status || a.code() != code {
		t.Fatalf("got %d %q, want %d %q:\n%s", a.Code, a.code(), status, code, a.Body)
	}
	return a
}

// with returns doc with some of its properties replaced; nil removes one.
func with(t *testing.T, doc string, changes map[string]any) string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range changes {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, err := json.Marshal(m, json.Deterministic(true))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func basil() string {
	return `{"name":"Basil","species_id":"` + speciesID("monstera-deliciosa").String() + `","location":"indoor","place":"kitchen",
		"in_ground":false,"pot_diameter_cm":18,"f_exposure":1.0,"f_rain":0}`
}

const ghostOrchid = `{"common_name":"Ghost orchid","scientific_name":"Dendrophylax lindenii","description":"","care_advice":"",
	"substrate":"coir","kc":0.5,"mad":0.4,"dormant_months":[],"dormancy_factor":1,"min_temp_c":10,"frost_tender":true,"retired":false,
	"tasks":[{"slug":"feed","kind":"fertilize","label":"Feed","interval_days":30,"active_months":[4,5,6],"only_in":null}]}`

// apiBodies is a body that each operation accepts, so that a test over every
// route gets as far as what it is about.
func apiBodies() map[string]string {
	return map[string]string{
		"addPlant":       basil(),
		"changePlant":    basil(),
		"changeTask":     `{"enabled":false}`,
		"logCareEvent":   `{"id":"` + uuid.NewString() + `","task":"water"}`,
		"addSpecies":     ghostOrchid,
		"changeSpecies":  ghostOrchid,
		"startDraft":     `{"name":"Hoya"}`,
		"addRoom":        `{"name":"Shed","source":"posted"}`,
		"renameRoom":     `{"name":"Loft"}`,
		"postReadings":   `{"readings":[{"temp_c":21,"humidity_pct":50}]}`,
		"addToken":       `{"name":"Pi"}`,
		"changeSettings": `{"timezone":"Europe/Rome","digest_hour":8}`,
		"setWebhook":     `{"url":"` + secretWebhook + `"}`,
		"invite":         `{"email":"cousin@example.com"}`,
		"useHousehold":   `{"id":"` + uuid.NewString() + `"}`,
		"startHousehold": `{"name":"Our flat","timezone":"Europe/Rome"}`,
	}
}

func bodyFor(t *testing.T, r apiRoute) string {
	t.Helper()
	body := apiBodies()[r.Name]
	if (body != "") != (r.Do.in != nothingType) {
		t.Fatalf("apiBodies has %q for %s, which takes %s", body, r.Name, r.Do.in)
	}
	return body
}

func pathFor(r apiRoute, id string) string {
	return strings.NewReplacer("{id}", id, "{event}", uuid.NewString(), "{slug}", "water", "{draft}", "none").Replace(r.path())
}

const documentFile = "openapi.json"

func TestTheAPIDocumentIsUpToDate(t *testing.T) {
	got, err := json.Marshal(openAPI(apiRoutes()), json.Deterministic(true), jsontext.WithIndent("  "), jsontext.EscapeForHTML(false))
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if os.Getenv("UPDATE_OPENAPI") != "" {
		if err := os.WriteFile(documentFile, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(documentFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is not what the API is. If the change is meant: UPDATE_OPENAPI=1 go test ./internal/web -run TestTheAPIDocument", documentFile)
	}
}

func TestTheAPIDocumentHoldsTogether(t *testing.T) {
	_, _, mux := testUI(t, nil)
	doc := callAPI(t, mux, nil, http.MethodGet, "/openapi.json", "").want(t, http.StatusOK, "").body
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	used := map[string]bool{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if name, ok := strings.CutPrefix(ref, "#/components/schemas/"); ok {
					used[name] = true
				}
			}
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(doc)
	for name := range used {
		if schemas[name] == nil {
			t.Errorf("%s is referred to and not there", name)
		}
	}
	names, operations := map[string]bool{}, 0
	for path, item := range doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			operations++
			id := op.(map[string]any)["operationId"].(string)
			if names[id] {
				t.Errorf("%s %s: the name %s is taken", method, path, id)
			}
			names[id] = true
		}
	}
	if operations != len(apiRoutes()) {
		t.Errorf("%d operations described, of %d", operations, len(apiRoutes()))
	}
}

// Every example body must satisfy the document's own list of properties, and
// what comes back must have exactly the properties the document promises.
func TestAnswersAreWhatTheDocumentSays(t *testing.T) {
	ui := accounts(t, func(ui *accountsUI, s *Server) { ui.people.signUp = true })
	operator := ui.as(operatorEmail)
	plant := callAPI(t, ui.mux, operator, http.MethodPost, "/plants", basil()).want(t, http.StatusCreated, "").str("id")
	room := callAPI(t, ui.mux, operator, http.MethodPost, "/rooms", `{"name":"Shed","source":"posted"}`).want(t, http.StatusCreated, "").str("id")
	schemas := openAPI(apiRoutes())["components"].(object)["schemas"].(object)

	var check func(at string, schema object, v any)
	check = func(at string, schema object, v any) {
		if ref, ok := schema["$ref"].(string); ok {
			schema = schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(object)
		}
		if either, ok := schema["anyOf"].([]any); ok {
			if v != nil {
				check(at, either[0].(object), v)
			}
			return
		}
		switch v := v.(type) {
		case map[string]any:
			props, ok := schema["properties"].(object)
			if !ok {
				return
			}
			for name := range v {
				if props[name] == nil {
					t.Errorf("%s.%s is not in the document", at, name)
				}
			}
			for name, prop := range props {
				if _, there := v[name]; !there {
					t.Errorf("%s.%s is missing", at, name)
				} else {
					check(at+"."+name, prop.(object), v[name])
				}
			}
		case []any:
			for _, item := range v {
				check(at+"[]", schema["items"].(object), item)
			}
		case nil:
			if kinds, ok := schema["type"].([]any); !ok || !slices.Contains(kinds, any("null")) {
				t.Errorf("%s is null, which the document rules out", at)
			}
		}
	}
	d := &document{schemas: object{}, types: map[string]reflect.Type{}}
	for path, id := range map[string]string{"/plants": plant, "/plants/{id}": plant, "/plants/{id}/events": plant, "/me": "", "/schedule": "",
		"/species": "", "/rooms": room, "/tokens": "", "/settings": "", "/diagnostics": "", "/people": "", "/account": "",
	} {
		callAPI(t, ui.mux, operator, http.MethodPost, "/plants/"+plant+"/events", `{"id":"`+uuid.NewString()+`","task":"water"}`)
		for _, r := range apiRoutes() {
			if r.Pattern == "GET "+path {
				got := callAPI(t, ui.mux, operator, http.MethodGet, pathFor(r, id), "").want(t, http.StatusOK, "")
				check(r.Name, d.schema(r.Do.out, leaving), got.body)
			}
		}
	}
}

func TestNoAPIRouteWorksWithoutASession(t *testing.T) {
	ui := accounts(t, nil)
	open := map[string]bool{"getDocument": true, "signOut": true}
	for _, r := range apiRoutes() {
		for name, hdr := range map[string]http.Header{
			"no cookie":       {},
			"dead session":    {"Cookie": {"__Host-session=" + memberEmail}},
			"made-up token":   {"Authorization": {"Bearer sgh_" + strings.Repeat("A", 43)}},
			"malformed token": {"Authorization": {"Bearer nonsense"}},
		} {
			got := callAPI(t, ui.mux, hdr, r.method(), pathFor(r, uuid.NewString()), bodyFor(t, r))
			if open[r.Name] {
				if got.Code >= 400 {
					t.Errorf("%s, %s = %d, though it needs no session", r.Name, name, got.Code)
				}
			} else if got.Code != http.StatusUnauthorized || got.code() != "signed_out" {
				t.Errorf("%s, %s = %d %q, want 401 signed_out", r.Name, name, got.Code, got.code())
			}
		}
	}
}

func TestWithoutAHouseholdTheAPIOffersOnlyAWayIn(t *testing.T) {
	ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.signUp = true })
	ui.people.user(strangerEmail)
	for _, r := range apiRoutes() {
		if r.Who != forHousehold {
			continue
		}
		callAPI(t, ui.mux, ui.as(strangerEmail), r.method(), pathFor(r, uuid.NewString()), bodyFor(t, r)).want(t, http.StatusForbidden, "no_household")
	}
	stranger := ui.as(strangerEmail)
	me := callAPI(t, ui.mux, stranger, http.MethodGet, "/me", "").want(t, http.StatusOK, "")
	if me.body["household"] != nil || me.body["may_start_household"] != true {
		t.Errorf("me = %v", me.body)
	}
	id := invite(t, ui, operatorEmail, strangerEmail)
	account := callAPI(t, ui.mux, stranger, http.MethodGet, "/account", "").want(t, http.StatusOK, "")
	if list := account.body["invitations"].([]any); len(list) != 1 || list[0].(map[string]any)["id"] != id.String() {
		t.Fatalf("invitations = %v", list)
	}
	callAPI(t, ui.mux, stranger, http.MethodPost, "/account/invitations/"+id.String()+"/accept", "").want(t, http.StatusNoContent, "")
	callAPI(t, ui.mux, stranger, http.MethodGet, "/plants", "").want(t, http.StatusOK, "")
	callAPI(t, ui.mux, stranger, http.MethodPost, "/households", apiBodies()["startHousehold"]).want(t, http.StatusConflict, "conflict")
}

func TestStartingAHouseholdThroughTheAPI(t *testing.T) {
	closed := accounts(t, nil)
	closed.people.user(strangerEmail)
	callAPI(t, closed.mux, closed.as(strangerEmail), http.MethodPost, "/households", apiBodies()["startHousehold"]).want(t, http.StatusForbidden, "forbidden")

	ui := accounts(t, func(ui *accountsUI, _ *Server) { ui.people.signUp = true })
	ui.people.user(strangerEmail)
	stranger := ui.as(strangerEmail)
	bad := callAPI(t, ui.mux, stranger, http.MethodPost, "/households", `{"name":" ","timezone":"Mars/Olympus"}`).want(t, http.StatusUnprocessableEntity, "invalid")
	if f := bad.fields(); f["name"] == nil || f["timezone"] == nil {
		t.Errorf("fields = %v", f)
	}
	made := callAPI(t, ui.mux, stranger, http.MethodPost, "/households", `{"name":" Our flat ","timezone":"Europe/Rome"}`).want(t, http.StatusCreated, "")
	me := callAPI(t, ui.mux, stranger, http.MethodGet, "/me", "")
	if hh := me.body["household"].(map[string]any); hh["id"] != made.str("id") || hh["name"] != "Our flat" {
		t.Errorf("me = %v, made = %v", me.body, made.body)
	}
}

func TestSignInOffTheAPIActsForTheOneHousehold(t *testing.T) {
	_, _, mux := testUI(t, nil)
	for _, r := range apiRoutes() {
		if r.Accounts {
			callAPI(t, mux, nil, r.method(), pathFor(r, uuid.NewString()), bodyFor(t, r)).want(t, http.StatusNotFound, "not_found")
		}
	}
	me := callAPI(t, mux, nil, http.MethodGet, "/me", "").want(t, http.StatusOK, "")
	if me.body["user"] != nil || me.body["operator"] != true || me.body["household"].(map[string]any)["id"] != hhA.String() {
		t.Errorf("me = %v", me.body)
	}
	callAPI(t, mux, nil, http.MethodGet, "/nowhere", "").want(t, http.StatusNotFound, "not_found")
	callAPI(t, mux, nil, http.MethodPatch, "/plants", "").want(t, http.StatusNotFound, "not_found")
}

func TestAPIWritesFromElsewhereAreRefused(t *testing.T) {
	ui := accounts(t, nil)
	for _, r := range apiRoutes() {
		if !r.writes() {
			continue
		}
		path, body := pathFor(r, uuid.NewString()), bodyFor(t, r)
		hdr := ui.as(operatorEmail)
		hdr.Set("Sec-Fetch-Site", "cross-site")
		callAPI(t, ui.mux, hdr, r.method(), path, body).want(t, http.StatusForbidden, "cross_site")

		if r.Who == forScript {
			continue
		}
		if body != "" {
			hdr = ui.as(operatorEmail)
			hdr.Set("Content-Type", "text/plain")
			callAPI(t, ui.mux, hdr, r.method(), path, body).want(t, http.StatusUnsupportedMediaType, "not_json")
		}
		if r.Who != forAnyone {
			hdr = ui.as(operatorEmail)
			hdr.Set(householdHeader, hhB.String())
			callAPI(t, ui.mux, hdr, r.method(), path, body).want(t, http.StatusConflict, "household_changed")
		}
	}
	if !ui.people.sessions[operatorEmail] || len(ui.db.plants) != 0 {
		t.Error("a refused write did something")
	}
	hdr := ui.as(operatorEmail)
	hdr.Set(householdHeader, hhA.String())
	callAPI(t, ui.mux, hdr, http.MethodPost, "/plants", basil()).want(t, http.StatusCreated, "")
}

func TestTheAPIKeepsHouseholdsApart(t *testing.T) {
	ui := accounts(t, nil)
	member, operator := ui.as(memberEmail), ui.as(operatorEmail)
	post := func(path, body string) string {
		return callAPI(t, ui.mux, operator, http.MethodPost, path, body).want(t, http.StatusCreated, "").str("id")
	}
	plant := post("/plants", with(t, basil(), map[string]any{"name": "Grandmother's fig"}))
	room := post("/rooms", `{"name":"Attic","source":"posted"}`)
	token := post("/tokens", `{"name":"Attic Pi"}`)
	event := uuid.NewString()
	callAPI(t, ui.mux, operator, http.MethodPost, "/plants/"+plant+"/events", `{"id":"`+event+`","task":"water"}`).want(t, http.StatusCreated, "")
	invitation := invite(t, ui, operatorEmail, "cousin@example.com").String()
	person := ui.people.users[operatorEmail].ID.String()
	owner, ownSpecies := hhA, fixtureSpecies()
	ownSpecies.Slug, ownSpecies.CommonName, ownSpecies.HouseholdID = "secret-fern", "Secret fern", &owner
	ui.db.addSpecies(ownSpecies)

	theirs := map[string]string{"plants": plant, "rooms": room, "tokens": token, "people": person, "invitations": invitation,
		"account": invitation, "species": speciesID("secret-fern").String()}
	secrets := []string{"Grandmother", "Attic", "Secret fern", operatorEmail, "cousin@example.com", hhA.String(), event}
	for _, id := range theirs {
		secrets = append(secrets, id)
	}
	tried := 0
	for _, r := range apiRoutes() {
		if r.Who == forScript || r.Name == "signOut" || r.Name == "signOutEverywhere" {
			continue
		}
		kind, _, _ := strings.Cut(r.path()[1:], "/")
		path := strings.ReplaceAll(pathFor(r, theirs[kind]), "none", "0123")
		got := callAPI(t, ui.mux, member, r.method(), path, bodyFor(t, r))
		if strings.Contains(r.path(), "{id}") {
			tried++
			if got.Code != http.StatusNotFound {
				t.Errorf("%s of another household = %d, want 404", r.Name, got.Code)
			}
		}
		for _, s := range secrets {
			if strings.Contains(got.Body.String(), s) {
				t.Errorf("%s shows another household %q", r.Name, s)
			}
		}
	}
	if tried < 15 {
		t.Errorf("only %d routes name something by id", tried)
	}
	for field, id := range map[string]string{"species_id": theirs["species"], "room_id": room} {
		got := callAPI(t, ui.mux, member, http.MethodPost, "/plants", with(t, basil(), map[string]any{field: id})).want(t, http.StatusUnprocessableEntity, "invalid")
		if got.fields()[field] == nil {
			t.Errorf("a plant with another household's %s: fields = %v", field, got.fields())
		}
	}
	callAPI(t, ui.mux, operator, http.MethodGet, "/plants/"+plant, "").want(t, http.StatusOK, "")
}

func TestAPIBodiesAreReadStrictly(t *testing.T) {
	_, _, mux := testUI(t, nil)
	post := func(body string) answer { return callAPI(t, mux, nil, http.MethodPost, "/plants", body) }
	for name, tc := range map[string]struct{ body, says string }{
		"not json":             {`{"name":`, "not valid JSON"},
		"two values":           {basil() + `{}`, "not valid JSON"},
		"unknown property":     {with(t, basil(), map[string]any{"nmae": "x"}), "/nmae"},
		"other case":           {with(t, basil(), map[string]any{"Name": "x"}), "/Name"},
		"a string for a count": {with(t, basil(), map[string]any{"pot_diameter_cm": "18"}), "/pot_diameter_cm"},
		"half a centimetre":    {with(t, basil(), map[string]any{"pot_diameter_cm": 18.5}), "/pot_diameter_cm"},
		"not a uuid":           {with(t, basil(), map[string]any{"species_id": "monstera"}), "/species_id"},
		"not a day":            {with(t, basil(), map[string]any{"last_watered": "yesterday"}), "/last_watered"},
		"null":                 {`null`, "must be an object"},
		"a list":               {`[]`, "not the kind"},
		"too large":            {`{"name":"` + strings.Repeat("x", maxBody) + `"}`, "over"},
	} {
		got := post(tc.body)
		if got.Code != http.StatusBadRequest || got.code() != "malformed" || !strings.Contains(got.Body.String(), tc.says) {
			t.Errorf("%s = %d %s, want 400 malformed saying %q", name, got.Code, got.Body, tc.says)
		}
	}
	got := post(`{"name":null,"location":"indoor"}`).want(t, http.StatusUnprocessableEntity, "invalid")
	for _, field := range []string{"name", "species_id", "place", "in_ground", "f_exposure", "f_rain"} {
		if got.fields()[field] != required {
			t.Errorf("%s: %v, want %q", field, got.fields()[field], required)
		}
	}
	for _, field := range []string{"pot_diameter_cm", "room_id", "kc_override", "last_watered", "location"} {
		if got.fields()[field] != nil {
			t.Errorf("%s may be left out here, and yet: %v", field, got.fields()[field])
		}
	}
	for path, body := range map[string]string{
		"/plants": with(t, basil(), map[string]any{"name": "Ba\x00sil"}),
		"/rooms":  `{"name":"Sh\u0000ed","source":"posted"}`,
		"/tokens": `{"name":"\u0000"}`,
	} {
		if got := callAPI(t, mux, nil, http.MethodPost, path, body).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["name"] == nil {
			t.Errorf("a NUL sent to %s: fields = %v", path, got.fields())
		}
	}
	nested := callAPI(t, mux, nil, http.MethodPost, "/species", strings.Replace(ghostOrchid, `"label":"Feed",`, "", 1)).want(t, http.StatusUnprocessableEntity, "invalid")
	if nested.fields()["tasks[0].label"] != required {
		t.Errorf("fields = %v", nested.fields())
	}
}

func TestTheWriteTokenGuardsTheAPI(t *testing.T) {
	_, _, mux := testUI(t, func(_ *memDB, s *Server) { s.WriteToken = "secret" })
	callAPI(t, mux, nil, http.MethodGet, "/plants", "").want(t, http.StatusOK, "")
	callAPI(t, mux, nil, http.MethodPost, "/plants", basil()).want(t, http.StatusUnauthorized, "signed_out")
	callAPI(t, mux, http.Header{"Authorization": {"Bearer secret"}}, http.MethodPost, "/plants", basil()).want(t, http.StatusCreated, "")
}

type brokenPlants struct{ PlantRepo }

var errBroken = errors.New("no database at 10.0.0.7")

func (brokenPlants) List(context.Context, domain.HouseholdID) ([]store.PlantWithSpecies, error) {
	return nil, errBroken
}

func TestAFailureIsLoggedAndNotTold(t *testing.T) {
	logs := captureLogs(t)
	ui := accounts(t, func(_ *accountsUI, s *Server) { s.Plants = brokenPlants{s.Plants} })
	got := callAPI(t, ui.mux, ui.as(operatorEmail), http.MethodGet, "/plants", "").want(t, http.StatusInternalServerError, "internal")
	if strings.Contains(got.Body.String(), "10.0.0.7") {
		t.Errorf("the answer says what broke: %s", got.Body)
	}
	if !strings.Contains(logs.String(), "10.0.0.7") || !strings.Contains(logs.String(), hhA.String()) || strings.Contains(logs.String(), operatorEmail) {
		t.Errorf("the log should have the cause and the household, and no address: %s", logs)
	}

	ui = accounts(t, nil)
	ui.people.broken = errBroken
	callAPI(t, ui.mux, ui.as(operatorEmail), http.MethodGet, "/me", "").want(t, http.StatusInternalServerError, "internal")
	ui.people.broken = nil
	delete(ui.people.households, hhA)
	callAPI(t, ui.mux, ui.as(operatorEmail), http.MethodGet, "/me", "").want(t, http.StatusInternalServerError, "internal")
}
