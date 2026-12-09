// Package auth authenticates editors of the admin UI: password login,
// opaque session tokens (only their SHA-256 hash is stored) and the
// middleware protecting /admin routes.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"

	"dramadar-backend/internal/db/sqlc"
)

// SessionTTL is how long a login stays valid.
const SessionTTL = 7 * 24 * time.Hour

// MinPasswordLength is the minimum length of an editor password.
const MinPasswordLength = 12

// Longest email and password a login may send; longer ones are refused
// before any work (an email address has at most 254 characters; bcrypt reads
// at most 72 bytes of a password).
const (
	maxEmailLength    = 254
	maxPasswordLength = 1024
)

var (
	// ErrInvalidCredentials is returned for an unknown email or a wrong password
	// (deliberately indistinguishable).
	ErrInvalidCredentials = errors.New("invalid email or password")
	// ErrTooManyAttempts is returned while an email is locked out after failures.
	ErrTooManyAttempts = errors.New("too many failed login attempts")
	// ErrUnauthenticated is returned for a missing, unknown or expired token.
	ErrUnauthenticated = errors.New("unauthenticated")
)

// Editor is a logged-in editor.
type Editor struct {
	ID    int64  `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

// Session is the result of a successful login. Token is shown only once.
type Session struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	Editor    Editor    `json:"editor"`
}

// Service implements login, logout and token checks.
type Service struct {
	q   *sqlc.Queries
	now func() time.Time
	// perClient and perEmail throttle failed logins (see limiter.go).
	perClient, perEmail *limiter
	// dummyHash is compared against when the email is unknown, so both
	// failure cases take the same time.
	dummyHash []byte
}

// NewService creates a Service.
func NewService(conn sqlc.DBTX, now func() time.Time) *Service {
	dummy, err := bcrypt.GenerateFromPassword([]byte("not-a-real-password"), bcrypt.DefaultCost)
	if err != nil {
		panic(err) // only fails on an invalid cost
	}
	return &Service{
		q: sqlc.New(conn), now: now, dummyHash: dummy,
		perClient: newLimiter(now, maxFailures, failureWindow),
		perEmail:  newLimiter(now, maxEmailFailures, emailWindow),
	}
}

// NormalizeEmail lowercases and trims an email address.
func NormalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Login checks the credentials and starts a session. client is who is
// logging in (the visitor's address), for the throttling of failed attempts.
func (s *Service) Login(ctx context.Context, client, email, password string) (Session, error) {
	email = NormalizeEmail(email)
	if email == "" || len(email) > maxEmailLength || len(password) > maxPasswordLength {
		return Session{}, ErrInvalidCredentials
	}
	// Counted before the password is checked: parallel attempts cannot get more tries
	clientKey := client + " " + email
	if !s.perClient.take(clientKey) || !s.perEmail.take(email) {
		return Session{}, ErrTooManyAttempts
	}

	row, err := s.q.GetEditorByEmail(ctx, email)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_ = bcrypt.CompareHashAndPassword(s.dummyHash, []byte(password))
		return Session{}, ErrInvalidCredentials
	case err != nil:
		return Session{}, err
	}
	if bcrypt.CompareHashAndPassword([]byte(row.PasswordHash), []byte(password)) != nil {
		return Session{}, ErrInvalidCredentials
	}
	s.perClient.reset(clientKey)
	s.perEmail.reset(email)

	token, hash, err := newToken()
	if err != nil {
		return Session{}, err
	}
	expires := s.now().Add(SessionTTL)
	if err := s.q.CreateSession(ctx, sqlc.CreateSessionParams{TokenHash: hash, EditorID: row.ID, ExpiresAt: expires}); err != nil {
		return Session{}, err
	}
	// Opportunistic cleanup; a failure here must not fail the login.
	_ = s.q.DeleteExpiredSessions(ctx, s.now())

	return Session{Token: token, ExpiresAt: expires, Editor: Editor{ID: row.ID, Email: row.Email, Name: row.Name}}, nil
}

// Authenticate returns the editor owning a valid session token.
func (s *Service) Authenticate(ctx context.Context, token string) (Editor, error) {
	if token == "" {
		return Editor{}, ErrUnauthenticated
	}
	row, err := s.q.GetSessionEditor(ctx, sqlc.GetSessionEditorParams{TokenHash: hashToken(token), Now: s.now()})
	if errors.Is(err, pgx.ErrNoRows) {
		return Editor{}, ErrUnauthenticated
	}
	if err != nil {
		return Editor{}, err
	}
	return Editor{ID: row.ID, Email: row.Email, Name: row.Name}, nil
}

// Logout ends a session; unknown tokens are ignored.
func (s *Service) Logout(ctx context.Context, token string) error {
	return s.q.DeleteSession(ctx, hashToken(token))
}

// CreateEditor adds an editor account.
func (s *Service) CreateEditor(ctx context.Context, email, name, password string) (int64, error) {
	email = NormalizeEmail(email)
	if email == "" || !strings.Contains(email, "@") {
		return 0, fmt.Errorf("invalid email %q", email)
	}
	if strings.TrimSpace(name) == "" {
		return 0, errors.New("name is required")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return 0, err
	}
	return s.q.CreateEditor(ctx, sqlc.CreateEditorParams{Email: email, Name: strings.TrimSpace(name), PasswordHash: hash})
}

// SetPassword changes an editor's password and ends every session of the
// account: whoever logged in with the old password is logged out.
func (s *Service) SetPassword(ctx context.Context, email, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	n, err := s.q.SetEditorPassword(ctx, sqlc.SetEditorPasswordParams{Email: NormalizeEmail(email), PasswordHash: hash})
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("no editor with email %q", email)
	}
	return s.q.DeleteEditorSessions(ctx, NormalizeEmail(email))
}

func hashPassword(password string) (string, error) {
	if len([]rune(password)) < MinPasswordLength {
		return "", fmt.Errorf("password must be at least %d characters", MinPasswordLength)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", err
	}
	return string(hash), nil
}

// newToken returns a random URL-safe token and its hash.
func newToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	return token, hashToken(token), nil
}

func hashToken(token string) []byte {
	h := sha256.Sum256([]byte(token))
	return h[:]
}
