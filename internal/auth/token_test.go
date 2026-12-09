package auth

import (
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const testSecret = "0123456789abcdef0123456789abcdef"

func TestTokenManagerRoundTrip(t *testing.T) {
	m := NewTokenManager(testSecret, "NexaRide", 15*time.Minute)
	raw, exp, err := m.Issue("user-1", "sess-1", "customer")
	if err != nil {
		t.Fatal(err)
	}
	if time.Until(exp) > 15*time.Minute || time.Until(exp) < 14*time.Minute {
		t.Fatalf("unexpected expiry %v", exp)
	}
	c, err := m.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.Subject != "user-1" || c.SessionID != "sess-1" || c.Role != "customer" {
		t.Fatalf("unexpected claims %+v", c)
	}
}

func TestTokenManagerRejects(t *testing.T) {
	m := NewTokenManager(testSecret, "NexaRide", 15*time.Minute)

	t.Run("expired", func(t *testing.T) {
		m2 := NewTokenManager(testSecret, "NexaRide", 15*time.Minute)
		m2.now = func() time.Time { return time.Now().Add(-time.Hour) }
		raw, _, _ := m2.Issue("u", "s", "customer")
		if _, err := m.Parse(raw); err == nil {
			t.Fatal("expected expired token to be rejected")
		}
	})
	t.Run("wrong secret", func(t *testing.T) {
		raw, _, _ := NewTokenManager("ffffffffffffffffffffffffffffffff", "NexaRide", time.Minute).Issue("u", "s", "customer")
		if _, err := m.Parse(raw); err == nil {
			t.Fatal("expected bad signature to be rejected")
		}
	})
	t.Run("wrong issuer", func(t *testing.T) {
		raw, _, _ := NewTokenManager(testSecret, "Other", time.Minute).Issue("u", "s", "customer")
		if _, err := m.Parse(raw); err == nil {
			t.Fatal("expected wrong issuer to be rejected")
		}
	})
	t.Run("alg none", func(t *testing.T) {
		tok := jwt.NewWithClaims(jwt.SigningMethodNone, AccessClaims{SessionID: "s",
			RegisteredClaims: jwt.RegisteredClaims{Subject: "u", Issuer: "NexaRide",
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Minute))}})
		raw, _ := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
		if _, err := m.Parse(raw); err == nil {
			t.Fatal("expected alg=none to be rejected")
		}
	})
}
