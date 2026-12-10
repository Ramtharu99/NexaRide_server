package notifications

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"testing"
)

func testServiceAccount(t *testing.T) []byte {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: mustPKCS8(t, key)})
	raw, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "nexaride-test",
		"client_email": "push@nexaride-test.iam.gserviceaccount.com", "private_key": string(pemKey),
	})
	return raw
}

func mustPKCS8(t *testing.T, k *rsa.PrivateKey) []byte {
	b, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNewFCMFromEnv(t *testing.T) {
	raw := testServiceAccount(t)
	for name, v := range map[string]string{
		"raw json": string(raw),
		"base64":   base64.StdEncoding.EncodeToString(raw),
	} {
		f, err := NewFCMFromEnv(v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if f.ProjectID() != "nexaride-test" {
			t.Fatalf("%s: project = %q", name, f.ProjectID())
		}
	}
	if _, err := NewFCMFromEnv("not-base64!!"); err == nil {
		t.Fatal("expected error for garbage value")
	}
	if _, err := NewFCMFromEnv(`{"type":"authorized_user"}`); err == nil {
		t.Fatal("expected error for non service-account JSON")
	}
}
