package identity

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const clientID, clientSecret = "client-1", "very-secret"

// fakeGoogle answers the token endpoint with an ID token of the given claims,
// for the code it was given and the verifier behind the challenge it saw.
type fakeGoogle struct {
	t         *testing.T
	challenge string
	claims    map[string]any
	status    int
	body      string
}

func (g *fakeGoogle) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if g.status != 0 {
		w.WriteHeader(g.status)
		_, _ = w.Write([]byte(g.body))
		return
	}
	sum := sha256.Sum256([]byte(r.PostFormValue("code_verifier")))
	for name, want := range map[string]string{
		"grant_type": "authorization_code", "code": "the-code", "client_id": clientID, "client_secret": clientSecret,
		"redirect_uri": "https://plants.example.com" + GoogleCallbackPath,
	} {
		if got := r.PostFormValue(name); got != want {
			g.t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		g.t.Error("the verifier does not match the challenge")
	}
	claims, _ := json.Marshal(g.claims)
	token := "e30." + base64.RawURLEncoding.EncodeToString(claims) + ".c2ln"
	_ = json.NewEncoder(w).Encode(map[string]string{"id_token": token, "access_token": "unused"})
}

func withGoogle(t *testing.T, w world) *fakeGoogle {
	t.Helper()
	g := &fakeGoogle{t: t}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	w.Google = &Google{ClientID: clientID, ClientSecret: clientSecret, TokenURL: srv.URL}
	return g
}

// goToGoogle starts a sign-in and returns the browser's state, and the callback
// query Google would send it back with.
func goToGoogle(t *testing.T, w world, g *fakeGoogle, next string, claims map[string]any) (string, url.Values) {
	t.Helper()
	dest, state, err := w.StartGoogle(next)
	if err != nil {
		t.Fatalf("StartGoogle: %v", err)
	}
	u, err := url.Parse(dest)
	if err != nil || !strings.HasPrefix(dest, googleAuthURL+"?") {
		t.Fatalf("destination = %q, %v", dest, err)
	}
	q := u.Query()
	if q.Get("client_id") != clientID || q.Get("scope") != "openid email" || q.Get("code_challenge_method") != "S256" ||
		q.Get("redirect_uri") != "https://plants.example.com"+GoogleCallbackPath || strings.Contains(dest, clientSecret) {
		t.Errorf("authorization request = %v", q)
	}
	g.challenge = q.Get("code_challenge")
	g.claims = map[string]any{
		"iss": "https://accounts.google.com", "aud": clientID, "exp": w.clock.Now().Add(time.Hour).Unix(),
		"nonce": q.Get("nonce"), "email": "Member@Example.com", "email_verified": true, "hd": "example.com",
	}
	for k, v := range claims {
		g.claims[k] = v
	}
	return state, url.Values{"state": {q.Get("state")}, "code": {"the-code"}}
}

func TestGoogleSignsIn(t *testing.T) {
	w := newWorld(t)
	g := withGoogle(t, w)
	state, q := goToGoogle(t, w, g, "/plants", nil)
	token, next, err := w.FinishGoogle(context.Background(), state, q)
	if err != nil || next != "/plants" {
		t.Fatalf("FinishGoogle = %q, %v", next, err)
	}
	if s, err := w.Authenticate(context.Background(), token); err != nil || s.User.Email != member {
		t.Errorf("Authenticate = %+v, %v; want the member", s, err)
	}
	// Both proofs of one address are one account.
	byLink, _ := w.Authenticate(context.Background(), mustSignIn(t, w, member))
	byGoogle, _ := w.Authenticate(context.Background(), token)
	if byLink.User != byGoogle.User || byLink.User.Email == "" {
		t.Errorf("a link signs in to %+v and Google to %+v", byLink.User, byGoogle.User)
	}
}

func TestWhatGoogleSaysIsChecked(t *testing.T) {
	other := errors.New("some other refusal")
	for _, c := range []struct {
		name   string
		claims map[string]any
		want   error // other: any error that is not one of the package's
	}{
		{"a Gmail address needs no domain", map[string]any{"email": "member@gmail.com", "hd": ""}, ErrNotAllowed},
		{"the older issuer", map[string]any{"iss": "accounts.google.com"}, nil},
		{"wrong issuer", map[string]any{"iss": "https://evil.example"}, other},
		{"wrong audience", map[string]any{"aud": "client-2"}, other},
		{"wrong nonce", map[string]any{"nonce": "x"}, other},
		{"no nonce", map[string]any{"nonce": ""}, other},
		{"expired", map[string]any{"exp": start.Unix()}, other},
		{"unverified", map[string]any{"email_verified": false}, ErrGoogleUnvouched},
		{"an address from elsewhere", map[string]any{"hd": ""}, ErrGoogleUnvouched},
		{"no address", map[string]any{"email": ""}, ErrGoogleUnvouched},
		{"nobody invited it", map[string]any{"email": stranger}, ErrNotAllowed},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			g := withGoogle(t, w)
			state, q := goToGoogle(t, w, g, "/", c.claims)
			token, _, err := w.FinishGoogle(context.Background(), state, q)
			switch {
			case errors.Is(c.want, other):
				if err == nil || errors.Is(err, ErrGoogleUnvouched) || errors.Is(err, ErrNotAllowed) {
					t.Errorf("err = %v, want the token refused", err)
				}
			case !errors.Is(err, c.want):
				t.Errorf("err = %v, want %v", err, c.want)
			}
			if (err == nil) != (token != "") {
				t.Errorf("token given = %v with err = %v", token != "", err)
			}
		})
	}
}

func TestACallbackNeedsTheBrowsersOwnState(t *testing.T) {
	w := newWorld(t)
	g := withGoogle(t, w)
	ctx := context.Background()
	mine, q := goToGoogle(t, w, g, "/", nil)
	theirs, theirQuery := goToGoogle(t, w, g, "/", nil)
	for name, c := range map[string]struct {
		state string
		q     url.Values
	}{
		"no cookie":              {"", q},
		"nonsense in the cookie": {"%%%", q},
		"an empty state":         {base64.RawURLEncoding.EncodeToString([]byte(`{}`)), url.Values{"code": {"the-code"}}},
		"somebody else's cookie": {theirs, q},
		"somebody else's code":   {mine, theirQuery},
	} {
		if token, _, err := w.FinishGoogle(ctx, c.state, c.q); !errors.Is(err, ErrGoogleStale) || token != "" {
			t.Errorf("%s: %v, want ErrGoogleStale", name, err)
		}
	}
	w.clock.advance(GoogleStateLife)
	if _, _, err := w.FinishGoogle(ctx, theirs, theirQuery); !errors.Is(err, ErrGoogleStale) {
		t.Errorf("after 10 minutes: %v, want ErrGoogleStale", err)
	}
}

func TestGoogleRefusals(t *testing.T) {
	w := newWorld(t)
	g := withGoogle(t, w)
	ctx := context.Background()
	state, q := goToGoogle(t, w, g, "/", nil)
	if _, _, err := w.FinishGoogle(ctx, state, url.Values{"state": q["state"], "error": {"access_denied"}}); !errors.Is(err, ErrGoogleCancelled) {
		t.Errorf("access_denied = %v, want ErrGoogleCancelled", err)
	}
	if _, _, err := w.FinishGoogle(ctx, state, url.Values{"state": q["state"], "error": {"x\nforged log line"}}); err == nil || strings.Contains(err.Error(), "forged") {
		t.Errorf("err = %v, want one that does not repeat the caller's text", err)
	}
	g.status, g.body = http.StatusUnauthorized, `{"error":"invalid_client","error_description":"quotes `+clientSecret+`"}`
	if _, _, err := w.FinishGoogle(ctx, state, q); err == nil || !strings.Contains(err.Error(), "invalid_client") || strings.Contains(err.Error(), clientSecret) {
		t.Errorf("err = %v, want Google's code and none of its text", err)
	}
	for _, body := range []string{"", "<html>", `{"id_token":"a.b"}`, `{"id_token":"a.!.c"}`, `{"id_token":"a.W10.c"}`} {
		g.status, g.body = http.StatusOK, body
		if _, _, err := w.FinishGoogle(ctx, state, q); err == nil {
			t.Errorf("answer %q was accepted", body)
		}
	}
	w.Google = nil
	if _, _, err := w.StartGoogle("/"); !errors.Is(err, ErrWayOff) {
		t.Errorf("StartGoogle with no Google = %v, want ErrWayOff", err)
	}
	if _, _, err := w.FinishGoogle(ctx, state, q); !errors.Is(err, ErrWayOff) {
		t.Errorf("FinishGoogle with no Google = %v, want ErrWayOff", err)
	}
}
