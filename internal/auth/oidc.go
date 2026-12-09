package auth

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// ExternalIdentity is the verified result of a Google or Apple identity token.
type ExternalIdentity struct {
	Subject        string
	Email          string
	EmailVerified  bool
	IsPrivateEmail bool
	Name           string
	Nonce          string
}

// IdentityVerifier verifies a provider-issued identity token (PRD §5.4, §5.5).
type IdentityVerifier interface {
	Verify(ctx context.Context, rawToken string) (*ExternalIdentity, error)
	Enabled() bool
}

const (
	GoogleJWKSURL = "https://www.googleapis.com/oauth2/v3/certs"
	AppleJWKSURL  = "https://appleid.apple.com/auth/keys"
)

var (
	GoogleIssuers = []string{"https://accounts.google.com", "accounts.google.com"}
	AppleIssuers  = []string{"https://appleid.apple.com"}
)

var errInvalidIdentityToken = errors.New("invalid identity token")

// OIDCVerifier validates RS256 ID tokens against a provider's JWKS:
// signature, issuer, audience, expiry and issued-at.
type OIDCVerifier struct {
	keys      *JWKSCache
	issuers   []string
	audiences []string
	now       func() time.Time
}

func NewOIDCVerifier(keys *JWKSCache, issuers, audiences []string) *OIDCVerifier {
	return &OIDCVerifier{keys: keys, issuers: issuers, audiences: audiences, now: time.Now}
}

func NewGoogleVerifier(clientIDs []string) *OIDCVerifier {
	return NewOIDCVerifier(NewJWKSCache(GoogleJWKSURL, nil), GoogleIssuers, clientIDs)
}

func NewAppleVerifier(clientIDs []string) *OIDCVerifier {
	return NewOIDCVerifier(NewJWKSCache(AppleJWKSURL, nil), AppleIssuers, clientIDs)
}

func (v *OIDCVerifier) Enabled() bool { return len(v.audiences) > 0 }

func (v *OIDCVerifier) Verify(ctx context.Context, raw string) (*ExternalIdentity, error) {
	if !v.Enabled() {
		return nil, errors.New("identity provider not configured")
	}
	claims := jwt.MapClaims{}
	_, err := jwt.ParseWithClaims(raw, claims,
		func(t *jwt.Token) (any, error) {
			kid, _ := t.Header["kid"].(string)
			if kid == "" {
				return nil, errors.New("missing kid")
			}
			return v.keys.Key(ctx, kid)
		},
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithAudience(v.audiences...),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithTimeFunc(v.now),
		jwt.WithLeeway(time.Minute),
	)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errInvalidIdentityToken, err)
	}

	iss, _ := claims.GetIssuer()
	if !slices.Contains(v.issuers, iss) {
		return nil, fmt.Errorf("%w: unexpected issuer %q", errInvalidIdentityToken, iss)
	}
	sub, _ := claims.GetSubject()
	if sub == "" {
		return nil, fmt.Errorf("%w: missing subject", errInvalidIdentityToken)
	}

	id := &ExternalIdentity{
		Subject:        sub,
		EmailVerified:  claimBool(claims["email_verified"]),
		IsPrivateEmail: claimBool(claims["is_private_email"]),
	}
	id.Email, _ = claims["email"].(string)
	id.Name, _ = claims["name"].(string)
	id.Nonce, _ = claims["nonce"].(string)
	return id, nil
}

// Apple sends some boolean claims as the strings "true"/"false".
func claimBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return b == "true"
	}
	return false
}

// JWKSCache fetches and caches a provider's RSA signing keys, refreshing on
// expiry or when an unknown key ID is seen (key rotation).
type JWKSCache struct {
	url    string
	client *http.Client

	mu          sync.Mutex
	keys        map[string]*rsa.PublicKey
	expiresAt   time.Time
	lastFetched time.Time
}

func NewJWKSCache(url string, client *http.Client) *JWKSCache {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &JWKSCache{url: url, client: client}
}

const (
	jwksDefaultTTL      = time.Hour
	jwksMinRefetchDelay = 30 * time.Second
)

func (c *JWKSCache) Key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	if key, ok := c.keys[kid]; ok && now.Before(c.expiresAt) {
		return key, nil
	}
	// Refresh when stale, or when kid is unknown (but not more than once per delay window).
	if now.After(c.expiresAt) || now.Sub(c.lastFetched) > jwksMinRefetchDelay {
		if err := c.fetch(ctx); err != nil {
			if key, ok := c.keys[kid]; ok { // fall back to the stale key on fetch failure
				return key, nil
			}
			return nil, err
		}
	}
	if key, ok := c.keys[kid]; ok {
		return key, nil
	}
	return nil, fmt.Errorf("unknown signing key %q", kid)
}

type jwkSet struct {
	Keys []struct {
		Kty string `json:"kty"`
		Kid string `json:"kid"`
		Use string `json:"use"`
		N   string `json:"n"`
		E   string `json:"e"`
	} `json:"keys"`
}

func (c *JWKSCache) fetch(ctx context.Context) error {
	c.lastFetched = time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("jwks fetch: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("jwks fetch: status %d", resp.StatusCode)
	}

	var set jwkSet
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 1<<20)).Decode(&set); err != nil {
		return fmt.Errorf("jwks decode: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey, len(set.Keys))
	for _, k := range set.Keys {
		if k.Kty != "RSA" || (k.Use != "" && k.Use != "sig") {
			continue
		}
		pub, err := parseRSAKey(k.N, k.E)
		if err != nil {
			continue
		}
		keys[k.Kid] = pub
	}
	if len(keys) == 0 {
		return errors.New("jwks: no usable keys")
	}
	c.keys = keys
	c.expiresAt = time.Now().Add(maxAge(resp.Header.Get("Cache-Control")))
	return nil
}

func parseRSAKey(nB64, eB64 string) (*rsa.PublicKey, error) {
	n, err := base64.RawURLEncoding.DecodeString(nB64)
	if err != nil {
		return nil, err
	}
	e, err := base64.RawURLEncoding.DecodeString(eB64)
	if err != nil {
		return nil, err
	}
	exp := new(big.Int).SetBytes(e)
	if !exp.IsInt64() || exp.Int64() < 3 || exp.Int64() > 1<<31-1 {
		return nil, errors.New("invalid exponent")
	}
	return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exp.Int64())}, nil
}

func maxAge(cacheControl string) time.Duration {
	var secs int
	for i := 0; i+8 <= len(cacheControl); i++ {
		if cacheControl[i:i+8] == "max-age=" {
			if _, err := fmt.Sscanf(cacheControl[i+8:], "%d", &secs); err == nil && secs > 0 {
				return min(time.Duration(secs)*time.Second, 24*time.Hour)
			}
		}
	}
	return jwksDefaultTTL
}
