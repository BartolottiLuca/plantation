package identity

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	googleAuthURL  = "https://accounts.google.com/o/oauth2/v2/auth"
	googleTokenURL = "https://oauth2.googleapis.com/token"
	googleTimeout  = 10 * time.Second

	// GoogleStateLife is how long somebody may take at Google.
	GoogleStateLife = 10 * time.Minute

	GoogleCallbackPath = "/sign-in/google/callback"
)

var (
	// ErrGoogleCancelled means the person said no at Google.
	ErrGoogleCancelled = errors.New("identity: cancelled at Google")
	// ErrGoogleStale means the callback does not belong to a sign-in this browser
	// started in the last few minutes.
	ErrGoogleStale = errors.New("identity: not a sign-in this browser started")
	// ErrGoogleUnvouched means Google does not know who holds the address today.
	ErrGoogleUnvouched = errors.New("identity: Google does not vouch for this address")
)

// Google is the authorization code flow with PKCE, over net/http alone.
type Google struct {
	ClientID string
	// ClientSecret must never be logged.
	ClientSecret string
	// AuthURL and TokenURL are Google's when empty.
	AuthURL, TokenURL string
	HTTP              *http.Client
}

// googleState is what the browser keeps while its owner is at Google.
type googleState struct {
	State    string    `json:"s"`
	Nonce    string    `json:"n"`
	Verifier string    `json:"v"`
	Next     string    `json:"to"`
	Expires  time.Time `json:"exp"`
}

// StartGoogle returns where to send the browser, and what it must bring back.
func (s *Service) StartGoogle(next string) (dest, state string, err error) {
	if s.Google == nil {
		return "", "", ErrWayOff
	}
	st := googleState{
		State: newToken(), Nonce: newToken(), Verifier: newToken(),
		Next: SafeNext(next), Expires: s.Clock.Now().Add(GoogleStateLife),
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return "", "", fmt.Errorf("starting Google sign-in: %w", err)
	}
	challenge := sha256.Sum256([]byte(st.Verifier))
	q := url.Values{
		"client_id":             {s.Google.ClientID},
		"redirect_uri":          {s.url(GoogleCallbackPath, nil)},
		"response_type":         {"code"},
		"scope":                 {"openid email"},
		"state":                 {st.State},
		"nonce":                 {st.Nonce},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"},
		// Without it a person signed in to one Google account is never asked which.
		"prompt": {"select_account"},
	}
	return or(s.Google.AuthURL, googleAuthURL) + "?" + q.Encode(), base64.RawURLEncoding.EncodeToString(raw), nil
}

// FinishGoogle takes what StartGoogle gave the browser and the callback's query,
// and returns the token of a new session and where to go next.
func (s *Service) FinishGoogle(ctx context.Context, state string, q url.Values) (session, next string, err error) {
	if s.Google == nil {
		return "", "", ErrWayOff
	}
	var st googleState
	raw, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || json.Unmarshal(raw, &st) != nil || st.State == "" ||
		subtle.ConstantTimeCompare([]byte(st.State), []byte(q.Get("state"))) != 1 ||
		!s.Clock.Now().Before(st.Expires) {
		return "", "", ErrGoogleStale
	}
	if code := q.Get("error"); code != "" {
		if code == "access_denied" {
			return "", "", ErrGoogleCancelled
		}
		return "", "", fmt.Errorf("signing in at Google: %s", oauthCode(code))
	}
	claims, err := s.Google.exchange(ctx, q.Get("code"), st.Verifier, s.url(GoogleCallbackPath, nil))
	if err != nil {
		return "", "", err
	}
	email, err := claims.email(s.Google.ClientID, st.Nonce, s.Clock.Now())
	if err != nil {
		return "", "", err
	}
	session, err = s.signIn(ctx, email)
	return session, SafeNext(st.Next), err
}

type idClaims struct {
	Issuer        string `json:"iss"`
	Audience      string `json:"aud"`
	Expires       int64  `json:"exp"`
	Nonce         string `json:"nonce"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Domain        string `json:"hd"`
}

func (g *Google) exchange(ctx context.Context, code, verifier, redirect string) (idClaims, error) {
	ctx, cancel := context.WithTimeout(ctx, googleTimeout)
	defer cancel()
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"code_verifier": {verifier},
		"redirect_uri":  {redirect},
		"client_id":     {g.ClientID},
		"client_secret": {g.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, or(g.TokenURL, googleTokenURL), strings.NewReader(form.Encode()))
	if err != nil {
		return idClaims{}, fmt.Errorf("asking Google for a token: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := g.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return idClaims{}, fmt.Errorf("asking Google for a token: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	var body struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&body)
	if res.StatusCode != http.StatusOK {
		return idClaims{}, fmt.Errorf("asking Google for a token: status %d, %s", res.StatusCode, oauthCode(body.Error))
	}
	if err != nil {
		return idClaims{}, errors.New("asking Google for a token: unreadable answer")
	}
	return parseIDToken(body.IDToken)
}

// parseIDToken reads the claims and does not check the signature: the token came
// straight from Google over TLS in answer to our secret (SPEC §19).
func parseIDToken(token string) (idClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return idClaims{}, errors.New("reading Google's ID token: malformed")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return idClaims{}, errors.New("reading Google's ID token: malformed")
	}
	var c idClaims
	if json.Unmarshal(raw, &c) != nil {
		return idClaims{}, errors.New("reading Google's ID token: malformed")
	}
	return c, nil
}

// email is the address the claims prove, or why they prove none.
func (c idClaims) email(clientID, nonce string, now time.Time) (string, error) {
	switch {
	case c.Issuer != "https://accounts.google.com" && c.Issuer != "accounts.google.com":
		return "", errors.New("reading Google's ID token: wrong issuer")
	case c.Audience != clientID:
		return "", errors.New("reading Google's ID token: made for another client")
	case nonce == "" || c.Nonce != nonce:
		return "", errors.New("reading Google's ID token: wrong nonce")
	case !now.Before(time.Unix(c.Expires, 0)):
		return "", errors.New("reading Google's ID token: expired")
	}
	email, err := ParseEmail(c.Email)
	if err != nil {
		return "", ErrGoogleUnvouched
	}
	_, host, _ := strings.Cut(email, "@")
	if !c.EmailVerified || (host != "gmail.com" && host != "googlemail.com" && c.Domain == "") {
		return "", ErrGoogleUnvouched
	}
	return email, nil
}

var oauthCodeShape = regexp.MustCompile(`^[a-z_]{1,40}$`)

// oauthCode keeps a registered error code, which says what is misconfigured, and
// nothing else a caller could have written.
func oauthCode(code string) string {
	if !oauthCodeShape.MatchString(code) {
		return "no reason given"
	}
	return code
}

func or(v, fallback string) string {
	if v == "" {
		return fallback
	}
	return v
}
