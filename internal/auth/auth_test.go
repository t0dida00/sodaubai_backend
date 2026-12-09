package auth

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"dramadar-backend/internal/db/dbtest"
)

func TestLoginThrottling(t *testing.T) {
	ctx := context.Background()
	svc := NewService(dbtest.New(t), time.Now)
	const email, password = "an@example.com", "mat-khau-that-dai-123"
	if _, err := svc.CreateEditor(ctx, email, "An", password); err != nil {
		t.Fatal(err)
	}

	// An attacker's failures stop the attacker...
	for range maxFailures {
		if _, err := svc.Login(ctx, "203.0.113.9", email, "sai"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("wrong password: %v", err)
		}
	}
	if _, err := svc.Login(ctx, "203.0.113.9", email, password); !errors.Is(err, ErrTooManyAttempts) {
		t.Errorf("attacker after max failures: %v, want too many attempts", err)
	}
	// ...but do not lock the editor out from their own address.
	if _, err := svc.Login(ctx, "198.51.100.7", email, password); err != nil {
		t.Errorf("editor from another address: %v", err)
	}

	// Oversized input is refused before any work.
	if _, err := svc.Login(ctx, "198.51.100.7", strings.Repeat("a", 300)+"@x.vn", password); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("huge email: %v", err)
	}
	if len(svc.perEmail.attempts) > 1 {
		t.Errorf("a huge email was remembered: %d keys", len(svc.perEmail.attempts))
	}
}

func TestSetPasswordEndsSessions(t *testing.T) {
	ctx := context.Background()
	svc := NewService(dbtest.New(t), time.Now)
	const email, password = "an@example.com", "mat-khau-that-dai-123"
	if _, err := svc.CreateEditor(ctx, email, "An", password); err != nil {
		t.Fatal(err)
	}
	session, err := svc.Login(ctx, "198.51.100.7", email, password)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SetPassword(ctx, email, "mat-khau-moi-rat-dai-456"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, session.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("old session after a password change: %v, want unauthenticated", err)
	}
}
