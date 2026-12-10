package mail

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestResendSender(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&got)
		if got["subject"] == "fail" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"bad from"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"abc"}`))
	}))
	defer srv.Close()

	s, err := NewResendSender("re_test", "NexaRide <no-reply@example.com>")
	if err != nil {
		t.Fatal(err)
	}
	s.endpoint = srv.URL
	if err := s.Send(context.Background(), Message{To: "a@example.com", Subject: "Hi", Text: "t", HTML: "<p>h</p>"}); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer re_test" || got["from"] != "NexaRide <no-reply@example.com>" || got["html"] != "<p>h</p>" {
		t.Fatalf("unexpected request: auth=%q body=%v", auth, got)
	}
	if to, _ := got["to"].([]any); len(to) != 1 || to[0] != "a@example.com" {
		t.Fatalf("to = %v", got["to"])
	}
	if err := s.Send(context.Background(), Message{To: "a@example.com", Subject: "fail"}); err == nil {
		t.Fatal("expected error on HTTP 422")
	}
	if _, err := NewResendSender("k", "not an address"); err == nil {
		t.Fatal("expected invalid from error")
	}
}
