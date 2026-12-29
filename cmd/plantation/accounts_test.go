package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/BartolottiLuca/plantation/internal/config"
	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/identity"
	"github.com/BartolottiLuca/plantation/internal/store"
	"github.com/BartolottiLuca/plantation/internal/weather"
)

const (
	operatorEmail = "operator@example.com"
	partnerEmail  = "partner@example.com"
	strangerEmail = "stranger@example.com"
)

// mailbox is a mail server that keeps what it is given.
type mailbox struct {
	port int
	mu   sync.Mutex
	to   map[string][]string
}

func newMailbox(t *testing.T) *mailbox {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	m := &mailbox{port: ln.Addr().(*net.TCPAddr).Port, to: map[string][]string{}}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go m.receive(conn)
		}
	}()
	return m
}

func (m *mailbox) receive(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	say := func(line string) { _, _ = io.WriteString(conn, line+"\r\n") }
	in := bufio.NewReader(conn)
	say("220 ready")
	var to string
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return
		}
		switch verb := strings.ToUpper(line[:4]); verb {
		case "RCPT":
			to = strings.Trim(strings.TrimSpace(line)[len("RCPT TO:"):], "<>")
			say("250 ok")
		case "DATA":
			say("354 go on")
			var raw strings.Builder
			for line, err = in.ReadString('\n'); err == nil && line != ".\r\n"; line, err = in.ReadString('\n') {
				raw.WriteString(strings.TrimPrefix(line, "."))
			}
			_, body, _ := strings.Cut(raw.String(), "\r\n\r\n")
			text, _ := io.ReadAll(quotedprintable.NewReader(strings.NewReader(body)))
			m.mu.Lock()
			m.to[to] = append(m.to[to], string(text))
			m.mu.Unlock()
			say("250 taken")
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

func (m *mailbox) sentTo(email string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.to[email])
}

// recordingMux remembers the patterns, so that a new route is covered without
// anyone adding it to a list.
type recordingMux struct {
	*http.ServeMux
	patterns []string
}

func (m *recordingMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.HandleFunc(pattern, h)
}

// app is the whole app on a real port, over pool.
type app struct {
	t      *testing.T
	url    string
	mux    *recordingMux
	people *identity.Service // nil while sign-in is off
	mail   *mailbox
	cfg    config.Config
}

func startApp(t *testing.T, pool *pgxpool.Pool, signIn config.SignIn) *app {
	t.Helper()
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(testWriter{t}, &slog.HandlerOptions{Level: slog.LevelWarn}))
	a := &app{t: t, mux: &recordingMux{ServeMux: http.NewServeMux()}, mail: newMailbox(t)}
	srv := httptest.NewServer(a.mux)
	t.Cleanup(srv.Close)
	a.url = srv.URL
	if signIn.Enabled {
		signIn.Operator = operatorEmail
		signIn.SMTP = config.SMTP{Host: "localhost", Port: a.mail.port, From: "sillgrove@example.com"}
	}
	a.cfg = config.Config{BaseURL: srv.URL, DiscordEnabled: true, SignIn: signIn}

	seeds := config.Seeds{Zone: zone(t, "Europe/London"), DigestHour: 9}
	if err := prepareDatabase(ctx, pool, seeds, log); err != nil {
		t.Fatal(err)
	}
	if err := prepareAccounts(ctx, pool, a.cfg.SignIn, log); err != nil {
		t.Fatal(err)
	}
	a.people = newIdentity(pool, a.cfg, wallClock{})
	if a.people != nil {
		t.Cleanup(a.people.Wait)
	}
	_, ui := newRuntime(pool, a.cfg, a.people, wallClock{}, &weather.NoopWeather{}, log)
	ui.Register(a.mux)
	return a
}

// browser keeps its cookies and does not follow redirects.
type browser struct {
	*app
	http *http.Client
}

type answer struct {
	status         int
	location, body string
	cookies        []*http.Cookie
}

func (a *app) browser() *browser {
	a.t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		a.t.Fatal(err)
	}
	return &browser{a, &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) do(method, path string, form url.Values) answer {
	b.t.Helper()
	req, err := http.NewRequest(method, b.url+path, strings.NewReader(form.Encode()))
	if err != nil {
		b.t.Fatal(err)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", b.url)
		req.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	res, err := b.http.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	return answer{res.StatusCode, res.Header.Get("Location"), string(body), res.Cookies()}
}

func (b *browser) page(path string, want ...string) string {
	b.t.Helper()
	got := b.do(http.MethodGet, path, nil)
	if got.status != http.StatusOK {
		b.t.Fatalf("GET %s = %d to %q\n%s", path, got.status, got.location, got.body)
	}
	for _, w := range want {
		if !strings.Contains(got.body, w) {
			b.t.Fatalf("GET %s does not contain %q\n%s", path, w, got.body)
		}
	}
	return got.body
}

// submit posts a form and returns where it leads.
func (b *browser) submit(path string, form url.Values) string {
	b.t.Helper()
	got := b.do(http.MethodPost, path, form)
	if got.status != http.StatusSeeOther {
		b.t.Fatalf("POST %s = %d, want 303\n%s", path, got.status, got.body)
	}
	return got.location
}

var signInLinkIn = regexp.MustCompile(`https?://\S+/sign-in/link\?\S+`)

// open signs in with a link, as somebody who clicks it does.
func (b *browser) open(link string) string {
	b.t.Helper()
	path, ok := strings.CutPrefix(link, b.url)
	if !ok {
		b.t.Fatalf("the link does not lead to this app")
	}
	b.page(path, "This link signs you in as")
	u, err := url.Parse(link)
	if err != nil {
		b.t.Fatal(err)
	}
	return b.submit("/sign-in/link", u.Query())
}

func (b *browser) signInByEmail(email string) string {
	b.t.Helper()
	before := len(b.mail.sentTo(email))
	if got := b.do(http.MethodPost, "/sign-in/email", url.Values{"email": {email}}); got.status != http.StatusOK {
		b.t.Fatalf("asking for a link = %d", got.status)
	}
	b.people.Wait()
	mails := b.mail.sentTo(email)
	if len(mails) != before+1 {
		b.t.Fatalf("%d emails arrived, want 1", len(mails)-before)
	}
	return b.open(signInLinkIn.FindString(mails[before]))
}

func speciesForm(common, scientific string) url.Values {
	return url.Values{
		"common_name": {common}, "scientific_name": {scientific}, "kc": {"0.7"}, "mad": {"0.5"}, "substrate": {"peat"},
		"dormancy_factor": {"1"}, "min_temp_c": {"10"},
	}
}

var intervalInput = regexp.MustCompile(`name="(base|min|max)_interval_days" type="number" min="1" value="(\d+)"`)

// addSpecies fills the form in by hand. The app works the intervals out and shows
// them once before it saves.
func (b *browser) addSpecies(common, scientific string) uuid.UUID {
	b.t.Helper()
	form := speciesForm(common, scientific)
	got := b.do(http.MethodPost, "/species/new", form)
	if got.status != http.StatusSeeOther {
		for _, m := range intervalInput.FindAllStringSubmatch(got.body, -1) {
			form.Set(m[1]+"_interval_days", m[2])
		}
		got = b.do(http.MethodPost, "/species/new", form)
	}
	id, ok := strings.CutPrefix(got.location, "/plants/new?species=")
	if !ok {
		b.t.Fatalf("adding a species = %d to %q\n%s", got.status, got.location, got.body)
	}
	return uuid.MustParse(id)
}

func plantForm(name string, species uuid.UUID) url.Values {
	return url.Values{
		"name": {name}, "species_id": {species.String()}, "location": {"indoor"}, "container": {"pot"},
		"pot_diameter_cm": {"18"}, "f_exposure": {"1.0"}, "f_rain": {"0.0"},
	}
}

func (b *browser) addPlant(name string, species uuid.UUID) uuid.UUID {
	b.t.Helper()
	at := b.submit("/plants/new", plantForm(name, species))
	id, _, _ := strings.Cut(strings.TrimPrefix(at, "/plants/"), "?")
	return uuid.MustParse(id)
}

// rowsOf is every row that belongs to hh, in every table that has a household or
// a plant.
func rowsOf(t *testing.T, pool *pgxpool.Pool, hh domain.HouseholdID) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, table := range strs(t, pool, `SELECT DISTINCT table_name::text FROM information_schema.columns
		WHERE table_schema = 'public' AND column_name IN ('household_id', 'plant_id') ORDER BY 1`) {
		where := `t.household_id = $1`
		if table == "users" {
			continue // the household somebody has in use changes as they work
		}
		if len(strs(t, pool, `SELECT 'x' FROM information_schema.columns
			WHERE table_schema = 'public' AND column_name = 'household_id' AND table_name = $1`, table)) == 0 {
			where = `t.plant_id IN (SELECT id FROM plants WHERE household_id = $1)`
		}
		out[table] = strs(t, pool, `SELECT to_jsonb(t)::text FROM `+table+` t WHERE `+where+` ORDER BY 1`, uuid.UUID(hh))
	}
	return out
}

// TestPhase3Proof is the gate of phase 3 (ROADMAP): a stranger signs up and sees
// nothing of the default household, whose partner joins by signing in. Only the
// mail server is fake.
func TestPhase3Proof(t *testing.T) {
	pool, _ := ownDatabase(t)
	app := startApp(t, pool, config.SignIn{Enabled: true, SignUpOpen: true})

	operator := app.browser()
	if got := operator.do(http.MethodGet, "/", nil); got.location != "/sign-in" {
		t.Fatalf("without a session / = %d to %q, want /sign-in", got.status, got.location)
	}
	if at := operator.signInByEmail(operatorEmail); at != "/" {
		t.Fatalf("signing in led to %s", at)
	}
	fern := operator.addSpecies("Staghorn fern", "Platycerium bifurcatum")
	fig := operator.addPlant("Grandmother's Fig", fern)
	operator.submit("/plants/"+fig.String()+"/care/water", url.Values{})
	operator.submit("/settings/household", url.Values{
		"timezone": {"Pacific/Auckland"}, "digest_hour": {"7"}, "latitude": {"-41.111"}, "longitude": {"172.222"},
	})
	operator.submit("/settings/household/webhook", url.Values{"webhook": {seedWebhook}})

	partner := app.browser()
	operator.submit("/settings/people/invite", url.Values{"email": {partnerEmail}})
	app.people.Wait()
	if mails := app.mail.sentTo(partnerEmail); len(mails) != 1 || !strings.Contains(mails[0], operatorEmail) || signInLinkIn.MatchString(mails[0]) {
		t.Fatalf("the invitation email should name who invites and hold no link that signs anyone in: %q", mails)
	}
	partner.signInByEmail(partnerEmail)
	if got := partner.do(http.MethodGet, "/plants", nil); got.location != "/welcome" {
		t.Fatalf("before accepting, /plants = %d to %q", got.status, got.location)
	}
	accept := regexp.MustCompile(`/invitations/[0-9a-f-]+/accept`).FindString(partner.page("/welcome", operatorEmail))
	partner.submit(accept, nil)
	partner.page("/plants", "Grandmother&#39;s Fig")
	partner.page("/settings/people", operatorEmail, partnerEmail)
	orchid := partner.addSpecies("Ghost orchid", "Dendrophylax lindenii")
	operator.page("/species", "Ghost orchid", "Only in your household")

	stranger := app.browser()
	if at := stranger.signInByEmail(strangerEmail); at != "/" {
		t.Fatalf("signing up led to %s", at)
	}
	stranger.page("/welcome", "Start a household")
	stranger.submit("/welcome/household", url.Values{"name": {"Next door"}, "timezone": {"Europe/Rome"}})
	stranger.page("/plants", "No plants yet")
	stranger.page("/species", "Staghorn fern") // the shared catalog is everybody's

	// An invitation the stranger must not be able to answer or withdraw.
	operator.submit("/settings/people/invite", url.Values{"email": {"cousin@example.com"}})
	invitation := strs(t, pool, `SELECT id::text FROM invitations`)[0]
	event := strs(t, pool, `SELECT id::text FROM care_events`)[0]
	member := strs(t, pool, `SELECT id::text FROM users WHERE email = $1`, operatorEmail)[0]
	secrets := []string{
		"Grandmother", fig.String(), "Ghost", "Dendrophylax", orchid.String(), operatorEmail, partnerEmail, "cousin@example.com",
		"Pacific/Auckland", "-41.111", "172.222", "seed-token", domain.DefaultHouseholdID.String(),
	}
	before := rowsOf(t, pool, domain.DefaultHouseholdID)
	for _, table := range []string{"plants", "care_events", "species", "household_settings", "notification_targets", "memberships", "invitations"} {
		if len(before[table]) == 0 {
			t.Fatalf("the default household has no row in %s: this proves nothing about it", table)
		}
	}
	tried := 0
	for _, pattern := range app.mux.patterns {
		method, path, _ := strings.Cut(pattern, " ")
		if strings.Contains(path, "sign-") {
			continue // these are about the stranger's own session
		}
		if strings.Contains(pattern, "/api/") {
			continue // phase 4 has a proof of its own
		}
		id := fig.String()
		switch {
		case strings.HasPrefix(path, "/events/"):
			id = event
		case strings.HasPrefix(path, "/species/"):
			id = orchid.String()
		case strings.HasPrefix(path, "/settings/people/{id}"):
			id = member
		case strings.Contains(path, "invitations/"):
			id = invitation
		}
		hasID := strings.Contains(path, "{id}")
		path = strings.NewReplacer("{$}", "", "{id}", id, "{slug}", "water").Replace(path)
		got := stranger.do(method, path, nil)
		tried++
		if hasID && got.status != http.StatusNotFound {
			t.Errorf("%s with the default household's id = %d, want 404", pattern, got.status)
		}
		for _, s := range secrets {
			if strings.Contains(got.body, s) {
				t.Errorf("%s shows the stranger %q", pattern, s)
			}
		}
	}
	if tried < 30 {
		t.Errorf("only %d routes were tried", tried)
	}
	if got := stranger.do(http.MethodPost, "/plants/new", plantForm("Sneaky", orchid)); got.status != http.StatusBadRequest {
		t.Errorf("a plant of the default household's private species = %d, want 400", got.status)
	}
	if got := stranger.do(http.MethodPost, "/species/"+fern.String()+"/edit", speciesForm("Renamed", "Platycerium bifurcatum")); got.status != http.StatusForbidden {
		t.Errorf("changing the shared catalog = %d, want 403", got.status)
	}
	if after := rowsOf(t, pool, domain.DefaultHouseholdID); !maps.EqualFunc(before, after, slices.Equal[[]string]) {
		t.Errorf("the stranger changed the default household:\nbefore %v\nafter  %v", before, after)
	}

	aloe := stranger.addSpecies("Tiger aloe", "Gonialoe variegata")
	stranger.addPlant("Windowsill Aloe", aloe)
	stranger.page("/plants", "Windowsill Aloe")
	stranger.page("/species", "Tiger aloe")
	for who, b := range map[string]*browser{"operator": operator, "partner": partner} {
		for _, path := range []string{"/", "/plants", "/plants/new", "/species"} {
			if body := b.page(path); strings.Contains(body, "Windowsill Aloe") || strings.Contains(body, "Tiger") {
				t.Errorf("%s of the %s shows the stranger's plant or species", path, who)
			}
		}
		if got := b.do(http.MethodGet, "/species/"+aloe.String()+"/edit", nil); got.status != http.StatusNotFound {
			t.Errorf("the %s opened the stranger's species: %d", who, got.status)
		}
	}

	partner.submit("/sign-out", nil)
	if got := partner.do(http.MethodGet, "/plants", nil); !strings.HasPrefix(got.location, "/sign-in") {
		t.Errorf("after signing out /plants = %d to %q", got.status, got.location)
	}
}

// databaseAt0008 is a database as the release before accounts left it, with a
// plant.
func databaseAt0008(t *testing.T) (*pgxpool.Pool, string) {
	t.Helper()
	pool, dsn := ownDatabase(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE schema_migrations (version text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`)
	const dir = "../../internal/store/migrations/"
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if f.Name() > "0009" {
			break
		}
		body, err := os.ReadFile(dir + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		exec(string(body))
		exec(`INSERT INTO schema_migrations (version) VALUES ($1)`, f.Name())
	}
	exec(`INSERT INTO household_settings (household_id, timezone) SELECT id, 'Europe/London' FROM households`)
	exec(`INSERT INTO species (slug, common_name, scientific_name, kc, substrate, mad, base_interval_days,
			min_interval_days, max_interval_days, dormancy_factor, min_temp_c, frost_tender, care_advice)
		VALUES ('monstera-deliciosa', 'Swiss cheese plant', 'Monstera deliciosa', 0.7, 'peat', 0.5, 7, 3, 21, 1, 10, true, '')`)
	exec(`INSERT INTO plants (id, household_id, name, species_slug, location, pot_diameter_cm, f_exposure, f_rain, acquired_at)
		SELECT gen_random_uuid(), id, 'Grandmother''s Fig', 'monstera-deliciosa', 'indoor', 18, 1, 0, now() FROM households`)
	return pool, dsn
}

// The release that brings accounts must not change how anybody gets in, and
// switching them on later must not lose anything.
func TestUpgradeWithTodaysConfigurationThenSwitchSignInOn(t *testing.T) {
	pool, dsn := databaseAt0008(t)
	before := startApp(t, pool, config.SignIn{}).browser()

	for _, path := range []string{"/", "/plants", "/species", "/settings/household"} {
		got := before.do(http.MethodGet, path, nil)
		if got.status != http.StatusOK || len(got.cookies) != 0 {
			t.Errorf("GET %s = %d with cookies %v, want 200 with none", path, got.status, got.cookies)
		}
	}
	before.page("/plants", "Grandmother&#39;s Fig", "Swiss cheese plant")
	for _, path := range []string{"/sign-in", "/settings/people", "/settings/account", "/welcome"} {
		if got := before.do(http.MethodGet, path, nil); got.status != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, got.status)
		}
	}
	monstera := strs(t, pool, `SELECT id::text FROM species WHERE slug = 'monstera-deliciosa'`)[0]
	edit := speciesForm("Swiss cheese", "Monstera deliciosa")
	edit.Set("base_interval_days", "7")
	edit.Set("min_interval_days", "3")
	edit.Set("max_interval_days", "21")
	before.submit("/species/"+monstera+"/edit", edit)
	before.addSpecies("Wax plant", "Hoya carnosa")
	if private := strs(t, pool, `SELECT slug FROM species WHERE household_id IS NOT NULL`); len(private) != 0 {
		t.Errorf("species %v are private to a household, want them in the shared catalog", private)
	}
	if n := strs(t, pool, `SELECT email FROM users`); len(n) != 0 {
		t.Errorf("%d accounts were made with sign-in off", len(n))
	}

	after := startApp(t, pool, config.SignIn{Enabled: true})
	setSignInEnv(t, dsn, after)
	var out bytes.Buffer
	if code := signInLink(nil, &out); code != 0 {
		t.Fatalf("sign-in-link exited %d", code)
	}
	operator := after.browser()
	operator.open(strings.TrimSpace(out.String()))
	operator.page("/plants", "Grandmother&#39;s Fig", "Swiss cheese")
	if len(after.mail.sentTo(operatorEmail)) != 0 {
		t.Error("the rescue link was emailed too")
	}

	// Sign-up is closed: a stranger is told nothing and sent nothing.
	stranger := after.browser()
	if got := stranger.do(http.MethodPost, "/sign-in/email", url.Values{"email": {strangerEmail}}); got.status != http.StatusOK {
		t.Errorf("a stranger asking for a link = %d, want the usual 200", got.status)
	}
	after.people.Wait()
	if len(after.mail.sentTo(strangerEmail)) != 0 {
		t.Error("a stranger was sent a link though sign-up is closed")
	}
}

func setSignInEnv(t *testing.T, dsn string, a *app) {
	t.Helper()
	for k, v := range map[string]string{
		"PLANTATION_DATABASE_URL": dsn, "PLANTATION_BASE_URL": a.url, "PLANTATION_WRITE_TOKEN": "",
		"PLANTATION_SIGN_IN_ENABLED": "true", "PLANTATION_OPERATOR_EMAIL": operatorEmail,
		"PLANTATION_SMTP_HOST": "localhost", "PLANTATION_SMTP_PORT": strconv.Itoa(a.mail.port), "PLANTATION_SMTP_FROM": "sillgrove@example.com",
	} {
		t.Setenv(k, v)
	}
}

func TestSignInLinkCommand(t *testing.T) {
	pool, dsn := ownDatabase(t)
	a := startApp(t, pool, config.SignIn{Enabled: true})
	setSignInEnv(t, dsn, a)
	if _, err := store.NewUserRepo(pool).EnsureMember(context.Background(), partnerEmail, domain.DefaultHouseholdID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		args     []string
		off      bool
		code     int
		wantLink bool
	}{
		{name: "the operator", code: 0, wantLink: true},
		{name: "a member, typed carelessly", args: []string{" Partner@Example.com "}, code: 0, wantLink: true},
		{name: "a stranger", args: []string{strangerEmail}, code: 1},
		{name: "not an address", args: []string{"nope"}, code: 2},
		{name: "two addresses", args: []string{partnerEmail, strangerEmail}, code: 2},
		{name: "sign-in off", off: true, code: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.off {
				t.Setenv("PLANTATION_SIGN_IN_ENABLED", "false")
			}
			var out bytes.Buffer
			if code := signInLink(tc.args, &out); code != tc.code {
				t.Fatalf("exit code = %d, want %d", code, tc.code)
			}
			if !tc.wantLink {
				if out.Len() != 0 {
					t.Errorf("wrote %d bytes to standard output", out.Len())
				}
				return
			}
			link := strings.TrimSuffix(out.String(), "\n")
			if signInLinkIn.FindString(link) != link {
				t.Fatal("standard output holds more than the link")
			}
			a.browser().open(link)
		})
	}
}

// Nothing that signs somebody in, and nobody's address, may reach a log.
func TestAccountsLogNoAddressAndNoToken(t *testing.T) {
	pool, _ := ownDatabase(t)
	var logged syncBuffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(was) })

	a := startApp(t, pool, config.SignIn{Enabled: true, SignUpOpen: true})
	if err := prepareAccounts(context.Background(), pool, a.cfg.SignIn, slog.Default()); err != nil {
		t.Fatal(err)
	}
	b := a.browser()
	b.signInByEmail(operatorEmail)
	b.submit("/settings/people/invite", url.Values{"email": {partnerEmail}})
	base, err := url.Parse(a.url)
	if err != nil {
		t.Fatal(err)
	}
	session := b.http.Jar.Cookies(base)
	if len(session) != 1 {
		t.Fatalf("%d cookies, want the session's", len(session))
	}
	b.do(http.MethodPost, "/sign-in/link", url.Values{"token": {"wrong"}})
	b.submit("/sign-out", nil)
	a.people.Wait()

	got := logged.String()
	if !strings.Contains(got, "signed in") || !strings.Contains(got, "row-level security") {
		t.Fatalf("the log misses what it should hold:\n%s", got)
	}
	link, err := url.Parse(signInLinkIn.FindString(a.mail.sentTo(operatorEmail)[0]))
	if err != nil {
		t.Fatal(err)
	}
	for name, secret := range map[string]string{
		"an address": "@example.com", "a session": session[0].Value, "a sign-in link": link.Query().Get("token"),
	} {
		if strings.Contains(got, secret) {
			t.Errorf("the log holds %s", name)
		}
	}
	for line := range strings.Lines(got) {
		if !json.Valid([]byte(line)) {
			t.Errorf("not JSON: %s", line)
		}
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestWaitUntilGivesUp(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	waitUntil(ctx, func() { <-never })
	if ctx.Err() == nil {
		t.Error("returned before either ended")
	}
	waitUntil(context.Background(), func() {})
}
