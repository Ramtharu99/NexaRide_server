package security

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math/big"
)

// NewOpaqueToken returns a URL-safe random token with 256 bits of entropy.
func NewOpaqueToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken returns a hex HMAC-SHA256 of token keyed with pepper. Only this hash
// is stored, so a database leak does not expose usable tokens (PRD §5.6).
func HashToken(token, pepper string) string {
	m := hmac.New(sha256.New, []byte(pepper))
	m.Write([]byte(token))
	return hex.EncodeToString(m.Sum(nil))
}

// SHA256Hex is used for Apple nonce comparison.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// NewNumericCode returns a uniformly random numeric code of n digits (e.g. an email OTP).
func NewNumericCode(n int) (string, error) {
	const digits = "0123456789"
	b := make([]byte, n)
	for i := range b {
		v, err := rand.Int(rand.Reader, big.NewInt(int64(len(digits))))
		if err != nil {
			return "", err
		}
		b[i] = digits[v.Int64()]
	}
	return string(b), nil
}
