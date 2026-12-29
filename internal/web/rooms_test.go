package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/google/uuid"
)

func TestRoomsPageAddsRenamesAndDeletes(t *testing.T) {
	s, _, mux := testUI(t, func(_ *memDB, s *Server) {
		s.BaseURL = siteURL
		s.TadoRooms = roomsByHousehold{hhA: {{RoomID: "7", Name: "Kitchen"}, {RoomID: "8", Name: "Studio"}}}
	})
	rooms := s.Rooms.(*memRooms)
	list := func() []domain.Room {
		got, _ := rooms.List(context.Background(), hhA)
		return got
	}

	empty := doGET(t, mux, "/settings/rooms")
	assertStatus(t, empty, http.StatusOK)
	assertContains(t, empty, "No rooms yet", "Kitchen", "Studio")
	assertNotContains(t, empty, "Make a token")

	assertStatus(t, doPOST(t, mux, "/settings/rooms", url.Values{"name": {"Kitchen"}, "source": {"tado"}, "tado_room_id": {"7"}}), http.StatusSeeOther)
	assertStatus(t, doPOST(t, mux, "/settings/rooms", url.Values{"name": {" Shed "}, "source": {"posted"}}), http.StatusSeeOther)
	got := list()
	if len(got) != 2 || got[0].TadoRoomID != "7" || got[0].Source != domain.RoomTado || got[1].Name != "Shed" || got[1].Source != domain.RoomPosted {
		t.Fatalf("rooms = %+v", got)
	}
	kitchen, shed := got[0], got[1]
	if _, err := rooms.AddSamples(context.Background(), hhA, []store.ClimateSample{{RoomID: kitchen.ID, ObservedAt: testNow, TempC: 21.46, HumidityPct: 47.6}}); err != nil {
		t.Fatal(err)
	}
	page := doGET(t, mux, "/settings/rooms")
	assertContains(t, page, "21.5 °C, 48 % humidity", "no reading yet", siteURL+"/api/v1/rooms/"+shed.ID.String()+"/readings", "Make a token")
	assertNotContains(t, page, `name="tado_room_id" value="7"`, kitchen.ID.String()+"/readings")
	assertContains(t, page, `name="tado_room_id" value="8"`)

	assertNotContains(t, page, "where it is called")

	studio := rooms.add(hhA, "Tado room 8", "8")
	assertContains(t, doGET(t, mux, "/settings/rooms"), "Tado, where it is called Studio")
	if err := rooms.Delete(context.Background(), hhA, studio.ID); err != nil {
		t.Fatal(err)
	}

	assertStatus(t, doPOST(t, mux, "/settings/rooms/"+shed.ID.String(), url.Values{"name": {"Greenhouse"}}), http.StatusSeeOther)
	taken := doPOST(t, mux, "/settings/rooms/"+shed.ID.String(), url.Values{"name": {"Kitchen"}})
	assertStatus(t, taken, http.StatusConflict)
	assertContains(t, taken, "already a room with that name")
	for name, form := range map[string]url.Values{
		"no name":          {"name": {"  "}, "source": {"posted"}},
		"long name":        {"name": {strings.Repeat("x", 101)}, "source": {"posted"}},
		"no source":        {"name": {"X"}},
		"tado with no id":  {"name": {"X"}, "source": {"tado"}},
		"posted with a id": {"name": {"X"}, "source": {"posted"}, "tado_room_id": {"9"}},
	} {
		if rec := doPOST(t, mux, "/settings/rooms", form); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, rec.Code)
		}
	}
	assertStatus(t, doPOST(t, mux, "/settings/rooms/"+kitchen.ID.String()+"/delete", nil), http.StatusSeeOther)
	if got := list(); len(got) != 1 || got[0].Name != "Greenhouse" {
		t.Errorf("rooms = %+v, want only the renamed one", got)
	}
}

func TestAnotherHouseholdsRoomsAndTokensAreNotFound(t *testing.T) {
	s, _, mux := testUI(t, nil)
	attic := s.Rooms.(*memRooms).add(hhB, "Attic", "")
	assertStatus(t, doPOSTAs(t, mux, hhB, "/settings/rooms/tokens", url.Values{"name": {"Their Pi"}}), http.StatusOK)
	theirs, _ := s.Tokens.List(context.Background(), hhB)

	assertNotContains(t, doGET(t, mux, "/settings/rooms"), "Attic", "Their Pi")
	for _, path := range []string{
		"/settings/rooms/" + attic.ID.String(),
		"/settings/rooms/" + attic.ID.String() + "/delete",
		"/settings/rooms/tokens/" + theirs[0].ID.String() + "/delete",
		"/settings/rooms/" + uuid.NewString() + "/delete",
	} {
		if rec := doPOST(t, mux, path, url.Values{"name": {"Mine now"}}); rec.Code != http.StatusNotFound {
			t.Errorf("POST %s = %d, want 404", path, rec.Code)
		}
	}
	assertContains(t, doGETAs(t, mux, hhB, "/settings/rooms"), "Attic", "Their Pi")
}

var shownToken = regexp.MustCompile(`sgh_[A-Za-z0-9_-]{43}`)

func TestATokenIsShownOnceAndLoggedNever(t *testing.T) {
	logs := captureLogs(t)
	s, _, mux := testUI(t, nil)
	made := doPOST(t, mux, "/settings/rooms/tokens", url.Values{"name": {"Pi"}})
	assertStatus(t, made, http.StatusOK)
	token := shownToken.FindString(html(made))
	if token == "" {
		t.Fatalf("no token on the page that made it:\n%s", html(made))
	}
	if strings.Index(html(made), token) > strings.Index(html(made), "Your rooms") {
		t.Error("the token is below the rooms, where nobody sees it before they leave")
	}
	if hh, err := s.Tokens.Household(context.Background(), hashToken(token), testNow); err != nil || hh != hhA {
		t.Errorf("the token shown is %v's, %v; want A's", hh, err)
	}
	again := doGET(t, mux, "/settings/rooms")
	assertContains(t, again, "Pi", "last used "+testNow.Format(time.DateOnly))
	assertNotContains(t, again, token)
	if strings.Contains(logs.String(), token) {
		t.Error("the token was logged")
	}

	other := shownToken.FindString(html(doPOST(t, mux, "/settings/rooms/tokens", url.Values{"name": {"Second"}})))
	if other == token {
		t.Error("two tokens are the same")
	}
	assertStatus(t, doPOST(t, mux, "/settings/rooms/tokens", url.Values{"name": {""}}), http.StatusBadRequest)
	for range 8 {
		assertStatus(t, doPOST(t, mux, "/settings/rooms/tokens", url.Values{"name": {"More"}}), http.StatusOK)
	}
	full := doPOST(t, mux, "/settings/rooms/tokens", url.Values{"name": {"Eleventh"}})
	assertStatus(t, full, http.StatusConflict)
	assertContains(t, full, "Delete one first")
}

func TestPresetRooms(t *testing.T) {
	s, _, mux := testUI(t, nil)
	rooms := func() []domain.Room {
		got, _ := s.Rooms.List(context.Background(), hhA)
		return got
	}
	assertContains(t, doGET(t, mux, "/settings/rooms"), "What is it like?", "Like most rooms", "Warm and dry, near a radiator (23 °C, 35 %)")
	assertStatus(t, doPOST(t, mux, "/settings/rooms", url.Values{"name": {"Bath"}, "source": {"preset"}, "like": {"22/65"}}), http.StatusSeeOther)
	got := rooms()
	if len(got) != 1 || got[0].Source != domain.RoomPreset || got[0].Preset == nil || *got[0].Preset != (domain.Preset{TempC: 22, HumidityPct: 65}) {
		t.Fatalf("rooms = %+v", got)
	}
	path := "/settings/rooms/" + got[0].ID.String()
	page := doGET(t, mux, "/settings/rooms")
	assertContains(t, page, "What you say it is like · 22 °C, 65 % humidity", `name="temp_c"`, "Save")
	assertNotContains(t, page, "no reading yet", "Make a token", "Bath and its readings")

	assertStatus(t, doPOST(t, mux, path, url.Values{"name": {"Bath"}, "temp_c": {"23.5"}, "humidity_pct": {"70"}}), http.StatusSeeOther)
	if got := rooms()[0].Preset; *got != (domain.Preset{TempC: 23.5, HumidityPct: 70}) {
		t.Errorf("preset = %+v", got)
	}
	for name, form := range map[string]url.Values{
		"none":       {"name": {"Bath"}},
		"half":       {"name": {"Bath"}, "temp_c": {"20"}},
		"too hot":    {"name": {"Bath"}, "temp_c": {"60"}, "humidity_pct": {"50"}},
		"not a one":  {"name": {"Bath"}, "temp_c": {"NaN"}, "humidity_pct": {"50"}},
		"not number": {"name": {"Bath"}, "temp_c": {"warm"}, "humidity_pct": {"50"}},
	} {
		if rec := doPOST(t, mux, path, form); rec.Code != http.StatusBadRequest {
			t.Errorf("changing it with %s = %d, want 400", name, rec.Code)
		}
	}
	for _, like := range []string{"", "nice", "NaN/50", "21/0"} {
		if rec := doPOST(t, mux, "/settings/rooms", url.Values{"name": {"X"}, "source": {"preset"}, "like": {like}}); rec.Code != http.StatusBadRequest {
			t.Errorf("a room that is like %q = %d, want 400", like, rec.Code)
		}
	}

	shed := s.Rooms.(*memRooms).add(hhA, "Shed", "")
	assertStatus(t, doPOST(t, mux, "/settings/rooms/"+shed.ID.String(), url.Values{"name": {"Shed"}, "temp_c": {"20"}, "humidity_pct": {"50"}}), http.StatusBadRequest)
}

func TestAPIPresetRooms(t *testing.T) {
	s, _, mux := testUI(t, nil)
	room := callAPI(t, mux, nil, http.MethodPost, "/rooms", `{"name":"Bath","source":"preset","preset":{"temp_c":22,"humidity_pct":65}}`).want(t, http.StatusCreated, "")
	preset, _ := room.body["preset"].(map[string]any)
	if room.str("source") != "preset" || preset["temp_c"] != 22.0 || preset["humidity_pct"] != 65.0 || room.body["latest"] != nil {
		t.Errorf("room = %v", room.body)
	}
	path := "/rooms/" + room.str("id")
	changed := callAPI(t, mux, nil, http.MethodPut, path, `{"name":"Bath","preset":{"temp_c":24,"humidity_pct":70}}`).want(t, http.StatusOK, "")
	if preset, _ := changed.body["preset"].(map[string]any); preset["temp_c"] != 24.0 {
		t.Errorf("changed = %v", changed.body)
	}
	shed := s.Rooms.(*memRooms).add(hhA, "Shed", "")
	for name, call := range map[string][3]string{
		"preset without one":  {http.MethodPost, "/rooms", `{"name":"X","source":"preset"}`},
		"posted with one":     {http.MethodPost, "/rooms", `{"name":"X","source":"posted","preset":{"temp_c":22,"humidity_pct":65}}`},
		"impossible":          {http.MethodPost, "/rooms", `{"name":"X","source":"preset","preset":{"temp_c":22,"humidity_pct":5}}`},
		"changed to none":     {http.MethodPut, path, `{"name":"Bath"}`},
		"a posted one gained": {http.MethodPut, "/rooms/" + shed.ID.String(), `{"name":"Shed","preset":{"temp_c":22,"humidity_pct":65}}`},
	} {
		if got := callAPI(t, mux, nil, call[0], call[1], call[2]).want(t, http.StatusUnprocessableEntity, "invalid"); got.fields()["preset"] == nil {
			t.Errorf("%s: fields = %v", name, got.fields())
		}
	}
	missing := callAPI(t, mux, nil, http.MethodPost, "/rooms", `{"name":"X","source":"preset","preset":{"temp_c":22}}`).want(t, http.StatusUnprocessableEntity, "invalid")
	if missing.fields()["preset.humidity_pct"] != "Required" {
		t.Errorf("fields = %v", missing.fields())
	}
}
