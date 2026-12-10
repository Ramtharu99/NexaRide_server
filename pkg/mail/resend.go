package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"time"
)

// ResendSender delivers email through Resend's HTTPS API (https://resend.com).
// Use it where outbound SMTP ports are blocked (e.g. Railway's Hobby plan).
type ResendSender struct {
	apiKey   string
	from     string
	endpoint string
	http     *http.Client
}

func NewResendSender(apiKey, from string) (*ResendSender, error) {
	if _, err := mail.ParseAddress(from); err != nil {
		return nil, fmt.Errorf("mail: invalid SMTP_FROM %q: %w", from, err)
	}
	return &ResendSender{
		apiKey: apiKey, from: from,
		endpoint: "https://api.resend.com/emails",
		http:     &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func (s *ResendSender) Send(ctx context.Context, msg Message) error {
	payload := map[string]any{"from": s.from, "to": []string{msg.To}, "subject": msg.Subject}
	if msg.HTML != "" {
		payload["html"] = msg.HTML
	}
	if msg.Text != "" {
		payload["text"] = msg.Text
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("mail: resend: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("mail: resend HTTP %d: %s", res.StatusCode, detail)
	}
	return nil
}
