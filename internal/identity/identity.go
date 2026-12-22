// Package identity proves who somebody is and remembers it (SPEC §19). It knows
// nothing of pages or cookies: web hands it tokens and is handed them.
package identity

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/BartolottiLuca/plantation/internal/domain"
	"github.com/BartolottiLuca/plantation/internal/limit"
	"github.com/BartolottiLuca/plantation/internal/store"
)

const (
	// InvitationLife is how long an invitation stays open.
	InvitationLife = 14 * 24 * time.Hour

	linkLife = 15 * time.Minute

	// SessionLongest is a session's longest life, however much it is used.
	SessionLongest = 365 * 24 * time.Hour
	sessionIdle    = 30 * 24 * time.Hour
	touchEvery     = 24 * time.Hour

	mailsPerAddress = 5   // an hour
	mailsInAll      = 100 // an hour

	// backgroundTimeout bounds what SendLink leaves running: a query and an email.
	backgroundTimeout = time.Minute
)

var (
	ErrBadEmail = errors.New("identity: not an email address")
	// ErrNotAllowed means the address is proved, and nobody has invited it.
	ErrNotAllowed = errors.New("identity: this address may not sign in")
	// ErrLinkSpent means a link that is unknown, used or too old. The three are
	// not told apart.
	ErrLinkSpent = errors.New("identity: the link has expired or was already used")
	ErrNoSession = errors.New("identity: no such session")
	// ErrWayOff means this way of signing in is not configured.
	ErrWayOff = errors.New("identity: this way of signing in is not configured")
)

// Users is who has an account. *store.UserRepo satisfies it.
type Users interface {
	Ensure(ctx context.Context, email string) (domain.User, error)
	MaySignIn(ctx context.Context, email string, now time.Time) (bool, error)
}

// Sessions keeps the hashes of tokens. *store.SessionRepo satisfies it.
type Sessions interface {
	Create(ctx context.Context, tokenHash []byte, user domain.UserID, now, expires time.Time) error
	Find(ctx context.Context, tokenHash []byte, now time.Time) (store.Session, error)
	Touch(ctx context.Context, tokenHash []byte, now time.Time, idle, longest time.Duration) error
	Delete(ctx context.Context, tokenHash []byte) error
	DeleteAll(ctx context.Context, user domain.UserID) error
	CreateLink(ctx context.Context, tokenHash []byte, email string, expires time.Time) error
	LinkEmail(ctx context.Context, tokenHash []byte, now time.Time) (string, error)
	RedeemLink(ctx context.Context, tokenHash []byte, now time.Time) (string, error)
}

var (
	_ Users    = (*store.UserRepo)(nil)
	_ Sessions = (*store.SessionRepo)(nil)
)

type Clock interface{ Now() time.Time }

// Mailer sends one plain-text email.
type Mailer interface {
	Send(ctx context.Context, m Message) error
}

type Message struct{ To, Subject, Body string }

type Options struct {
	Users    Users
	Sessions Sessions
	Clock    Clock
	// Mailer and Google are the ways to sign in. Nil means that one is off.
	Mailer Mailer
	Google *Google

	BaseURL string
	// Operator is the address, as ParseEmail returns it, that may always sign in.
	Operator   string
	SignUpOpen bool
}

type Service struct {
	Options
	byAddress  *limit.Limiter[string]
	inAll      *limit.Limiter[struct{}]
	background sync.WaitGroup
}

func New(o Options) *Service {
	return &Service{
		Options:   o,
		byAddress: limit.PerHour[string](mailsPerAddress),
		inAll:     limit.PerHour[struct{}](mailsInAll),
	}
}

func (s *Service) CanEmail() bool  { return s.Mailer != nil }
func (s *Service) CanGoogle() bool { return s.Google != nil }

func (s *Service) CanSignUp() bool { return s.SignUpOpen }

func (s *Service) IsOperator(u domain.User) bool { return u.Email == s.Operator }

// Wait returns once every email already asked for has been sent or has failed.
func (s *Service) Wait() { s.background.Wait() }

// SendLink emails a link that signs address in and then goes to next. The only
// error is ErrBadEmail or ErrWayOff: whether the address may sign in, and how
// long that took to find out, must not show (SPEC §19).
func (s *Service) SendLink(address, next string) error {
	if s.Mailer == nil {
		return ErrWayOff
	}
	email, err := ParseEmail(address)
	if err != nil {
		return err
	}
	s.inBackground("sending a sign-in link", func(ctx context.Context) error {
		ok, err := s.maySignIn(ctx, email)
		if err != nil || !ok {
			return err
		}
		if !s.mayMail(email) {
			return errTooManyMails
		}
		link, err := s.newLink(ctx, email, next)
		if err != nil {
			return err
		}
		return s.Mailer.Send(ctx, Message{
			To:      email,
			Subject: "Your Sillgrove sign-in link",
			Body: "Open this link to sign in to Sillgrove:\n\n" + link +
				"\n\nIt works once, for 15 minutes. If you did not ask for it, you can ignore this email.\n",
		})
	})
	return nil
}

// MailInvitation tells an invited address about it, if this deployment can send
// email. Neither address is a secret between the two people, and there is no
// link that signs anyone in.
func (s *Service) MailInvitation(email, inviter string) {
	if s.Mailer == nil {
		return
	}
	s.inBackground("sending an invitation", func(ctx context.Context) error {
		if !s.mayMail(email) {
			return errTooManyMails
		}
		return s.Mailer.Send(ctx, Message{
			To:      email,
			Subject: "You are invited to a household on Sillgrove",
			Body: inviter + " has invited you to look after their plants together on Sillgrove.\n\n" +
				"To answer, sign in with this email address within 14 days:\n\n" + s.url("/sign-in", nil) +
				"\n\nIf you do not know them, you can ignore this email.\n",
		})
	})
}

var errTooManyMails = errors.New("too many emails this hour")

// mayMail counts only emails that would really be sent, so somebody who asks for
// links to strangers' addresses cannot use up anyone's share.
func (s *Service) mayMail(email string) bool {
	now := s.Clock.Now()
	// Asked first, so that a refused address leaves nothing behind in memory.
	if !s.inAll.Ready(struct{}{}, now) {
		return false
	}
	return s.byAddress.Allow(email, now) && s.inAll.Allow(struct{}{}, now)
}

func (s *Service) inBackground(doing string, f func(context.Context) error) {
	s.background.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundTimeout)
		defer cancel()
		if err := f(ctx); err != nil {
			slog.Error(doing, "err", err)
		}
	})
}

// MintLink returns a link and sends nothing (SPEC §19, "the way back in").
func (s *Service) MintLink(ctx context.Context, address string) (string, error) {
	email, err := ParseEmail(address)
	if err != nil {
		return "", err
	}
	ok, err := s.maySignIn(ctx, email)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrNotAllowed
	}
	return s.newLink(ctx, email, "/")
}

func (s *Service) newLink(ctx context.Context, email, next string) (string, error) {
	token := newToken()
	if err := s.Sessions.CreateLink(ctx, hash(token), email, s.Clock.Now().Add(linkLife)); err != nil {
		return "", err
	}
	q := url.Values{"token": {token}}
	if next = SafeNext(next); next != "/" {
		q.Set("next", next)
	}
	return s.url("/sign-in/link", q), nil
}

func (s *Service) url(p string, q url.Values) string {
	out := strings.TrimRight(s.BaseURL, "/") + p
	if len(q) > 0 {
		out += "?" + q.Encode()
	}
	return out
}

// LinkEmail returns whom a link signs in, and does not spend it.
func (s *Service) LinkEmail(ctx context.Context, token string) (string, error) {
	email, err := s.Sessions.LinkEmail(ctx, hash(token), s.Clock.Now())
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrLinkSpent
	}
	return email, err
}

// RedeemLink spends a link and returns the token of a new session.
func (s *Service) RedeemLink(ctx context.Context, token string) (string, error) {
	email, err := s.Sessions.RedeemLink(ctx, hash(token), s.Clock.Now())
	if errors.Is(err, store.ErrNotFound) {
		return "", ErrLinkSpent
	}
	if err != nil {
		return "", err
	}
	return s.signIn(ctx, email)
}

// signIn starts a session for an address that has just been proved.
func (s *Service) signIn(ctx context.Context, email string) (string, error) {
	ok, err := s.maySignIn(ctx, email)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrNotAllowed
	}
	user, err := s.Users.Ensure(ctx, email)
	if err != nil {
		return "", err
	}
	token, now := newToken(), s.Clock.Now()
	if err := s.Sessions.Create(ctx, hash(token), user.ID, now, now.Add(sessionIdle)); err != nil {
		return "", err
	}
	slog.Info("signed in", "user_id", user.ID.String())
	return token, nil
}

func (s *Service) maySignIn(ctx context.Context, email string) (bool, error) {
	if s.SignUpOpen || email == s.Operator {
		return true, nil
	}
	return s.Users.MaySignIn(ctx, email, s.Clock.Now())
}

// Authenticate returns the live session a token belongs to, or ErrNoSession.
func (s *Service) Authenticate(ctx context.Context, token string) (store.Session, error) {
	now := s.Clock.Now()
	session, err := s.Sessions.Find(ctx, hash(token), now)
	if errors.Is(err, store.ErrNotFound) {
		return store.Session{}, ErrNoSession
	}
	if err != nil {
		return store.Session{}, err
	}
	if now.Sub(session.LastSeenAt) >= touchEvery {
		if err := s.Sessions.Touch(ctx, hash(token), now, sessionIdle, SessionLongest); err != nil {
			slog.Warn("recording session use", "user_id", session.User.ID.String(), "err", err)
		}
	}
	return session, nil
}

func (s *Service) SignOut(ctx context.Context, token string) error {
	return s.Sessions.Delete(ctx, hash(token))
}

func (s *Service) SignOutEverywhere(ctx context.Context, user domain.UserID) error {
	return s.Sessions.DeleteAll(ctx, user)
}

// newToken is 256 random bits. crypto/rand.Read never fails.
func newToken() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hash(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Quoted local parts and address literals are legal, and nobody signs in with
// one; leaving them out keeps every character an email header treats specially
// out of what is mailed.
var emailShape = regexp.MustCompile(`^[a-z0-9.!#$%&'*+/=?^_{|}~-]+@([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)

// ParseEmail is the only way in for an address somebody types: one bare address,
// lower-cased, because an account is its address (SPEC §19).
func ParseEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	if len(email) > 254 || !emailShape.MatchString(email) {
		return "", ErrBadEmail
	}
	return email, nil
}

const maxNext = 1000

// SafeNext returns a destination that is a path on this site, and "/" for
// anything else, so that signing in cannot be made to end somewhere else.
func SafeNext(raw string) string {
	if len(raw) > maxNext || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.Contains(raw, `\`) {
		return "/"
	}
	// Parse refuses control characters, which a browser would strip.
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || strings.HasPrefix(u.Path, "//") {
		return "/"
	}
	if p := path.Clean(u.Path); p == "/sign-in" || strings.HasPrefix(p, "/sign-in/") {
		return "/"
	}
	return raw
}
