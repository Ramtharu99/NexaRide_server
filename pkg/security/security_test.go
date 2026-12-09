package security

import "testing"

var fastParams = Argon2Params{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}

func TestHashAndVerifyPassword(t *testing.T) {
	hash, err := hashWithParams("Secret123", fastParams)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := VerifyPassword("Secret123", hash); err != nil || !ok {
		t.Fatalf("expected match, got ok=%v err=%v", ok, err)
	}
	if ok, _ := VerifyPassword("secret123", hash); ok {
		t.Fatal("expected mismatch for wrong password")
	}
	other, _ := hashWithParams("Secret123", fastParams)
	if other == hash {
		t.Fatal("hashes of the same password must differ (random salt)")
	}
}

func TestVerifyPasswordRejectsMalformedHash(t *testing.T) {
	for _, h := range []string{"", "plain", "$argon2i$v=19$m=1,t=1,p=1$c2FsdA$aGFzaA", "$argon2id$v=19$m=x$a$b"} {
		if _, err := VerifyPassword("x", h); err == nil {
			t.Errorf("expected error for %q", h)
		}
	}
}

func TestValidatePasswordStrength(t *testing.T) {
	cases := map[string]bool{
		"Secret123":    true,
		"short1A":      false,
		"alllower12":   false,
		"NoDigitsHere": false,
	}
	for pw, wantOK := range cases {
		if got := len(ValidatePasswordStrength(pw)) == 0; got != wantOK {
			t.Errorf("%q: ok=%v, want %v", pw, got, wantOK)
		}
	}
}

func TestHashTokenIsKeyed(t *testing.T) {
	a := HashToken("tok", "pepper-1")
	if a != HashToken("tok", "pepper-1") {
		t.Fatal("hash must be deterministic")
	}
	if a == HashToken("tok", "pepper-2") {
		t.Fatal("hash must depend on pepper")
	}
	t1, _ := NewOpaqueToken()
	t2, _ := NewOpaqueToken()
	if t1 == t2 || len(t1) != 43 {
		t.Fatalf("unexpected tokens %q %q", t1, t2)
	}
}
