package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"nexaride-backend/pkg/security"
)

type fakeProvider struct {
	key     *rsa.PrivateKey
	kid     string
	srv     *httptest.Server
	fetches atomic.Int32
}

func newFakeProvider(t *testing.T) *fakeProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &fakeProvider{key: key, kid: "kid-1"}
	p.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		p.fetches.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": p.kid, "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(p.srv.Close)
	return p
}

func (p *fakeProvider) sign(t *testing.T, claims jwt.MapClaims, kid string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = kid
	s, err := tok.SignedString(p.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func appleClaims() jwt.MapClaims {
	now := time.Now()
	return jwt.MapClaims{
		"iss": "https://appleid.apple.com", "aud": "com.nexaride.ios", "sub": "001234.abcd",
		"iat": now.Unix(), "exp": now.Add(10 * time.Minute).Unix(),
		"email": "xyz@privaterelay.appleid.com", "email_verified": "true", "is_private_email": "true",
	}
}

func TestOIDCVerifier(t *testing.T) {
	p := newFakeProvider(t)
	v := NewOIDCVerifier(NewJWKSCache(p.srv.URL, nil), AppleIssuers, []string{"com.nexaride.ios"})
	ctx := context.Background()

	id, err := v.Verify(ctx, p.sign(t, appleClaims(), p.kid))
	if err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	if id.Subject != "001234.abcd" || !id.EmailVerified || !id.IsPrivateEmail || id.Email != "xyz@privaterelay.appleid.com" {
		t.Fatalf("unexpected identity %+v", id)
	}

	bad := map[string]func(jwt.MapClaims){
		"wrong audience": func(c jwt.MapClaims) { c["aud"] = "com.evil.app" },
		"wrong issuer":   func(c jwt.MapClaims) { c["iss"] = "https://evil.example" },
		"expired":        func(c jwt.MapClaims) { c["exp"] = time.Now().Add(-time.Hour).Unix() },
		"missing exp":    func(c jwt.MapClaims) { delete(c, "exp") },
		"missing sub":    func(c jwt.MapClaims) { delete(c, "sub") },
	}
	for name, mutate := range bad {
		c := appleClaims()
		mutate(c)
		if _, err := v.Verify(ctx, p.sign(t, c, p.kid)); err == nil {
			t.Errorf("%s: expected rejection", name)
		}
	}

	// Token signed by a key not in the JWKS.
	other := newFakeProvider(t)
	if _, err := v.Verify(ctx, other.sign(t, appleClaims(), p.kid)); err == nil {
		t.Error("foreign signature: expected rejection")
	}
}

func TestOIDCVerifierDisabledWithoutAudience(t *testing.T) {
	v := NewOIDCVerifier(NewJWKSCache("http://unused", nil), GoogleIssuers, nil)
	if v.Enabled() {
		t.Fatal("verifier without client IDs must be disabled")
	}
	if _, err := v.Verify(context.Background(), "x"); err == nil {
		t.Fatal("expected error")
	}
}

func TestJWKSCacheThrottlesUnknownKid(t *testing.T) {
	p := newFakeProvider(t)
	c := NewJWKSCache(p.srv.URL, nil)
	ctx := context.Background()
	if _, err := c.Key(ctx, p.kid); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := c.Key(ctx, "unknown"); err == nil {
			t.Fatal("expected unknown kid error")
		}
	}
	if n := p.fetches.Load(); n != 1 {
		t.Fatalf("expected 1 JWKS fetch, got %d", n)
	}
}

func TestNonceMatches(t *testing.T) {
	raw := "random-nonce"
	if !nonceMatches(security.SHA256Hex(raw), raw) {
		t.Error("hashed nonce should match")
	}
	if !nonceMatches(raw, raw) {
		t.Error("raw nonce should match")
	}
	if nonceMatches(security.SHA256Hex(raw), "other") {
		t.Error("different nonce must not match")
	}
}

func TestClaimBool(t *testing.T) {
	if !claimBool(true) || !claimBool("true") || claimBool("false") || claimBool(nil) {
		t.Fatal("claimBool mismatch")
	}
}

func TestDisplayName(t *testing.T) {
	relay := "abc@privaterelay.appleid.com"
	normal := "sita@example.com"
	if displayName(" Sita ", &normal) != "Sita" ||
		displayName("", &normal) != "sita" ||
		displayName("", &relay) != "NexaRide User" ||
		displayName("", nil) != "NexaRide User" {
		t.Fatal("displayName mismatch")
	}
}
