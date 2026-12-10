package notifications

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// PushMessage is what one device receives.
type PushMessage struct {
	Title string
	Body  string
	Data  map[string]string // all values must be strings (FCM rule)
	Badge int               // iOS app icon badge (unread count)
}

// Pusher delivers one push to one device token.
type Pusher interface {
	Push(ctx context.Context, token string, m PushMessage) error
}

// ErrInvalidToken means the device token is dead (app uninstalled, token
// rotated); the caller must delete it. Other errors are treated as temporary.
var ErrInvalidToken = errors.New("fcm: invalid or unregistered device token")

// FCM sends pushes through the Firebase Cloud Messaging HTTP v1 API. FCM is
// free; for iOS, upload an APNs auth key (.p8) in the Firebase console and
// FCM relays to Apple's push service.
type FCM struct {
	projectID   string
	clientEmail string
	tokenURI    string
	key         any // *rsa.PrivateKey
	http        *http.Client
	endpoint    string // override in tests

	mu        sync.Mutex
	token     string
	expiresAt time.Time
}

type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
	TokenURI    string `json:"token_uri"`
}

// NewFCMFromFile loads a Firebase service-account JSON key
// (Firebase console → Project settings → Service accounts → Generate new private key).
func NewFCMFromFile(path string) (*FCM, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("fcm: read credentials: %w", err)
	}
	return NewFCM(raw)
}

// NewFCMFromEnv loads the same key from an environment variable holding either
// the raw JSON or its base64 encoding (for hosts where uploading files is awkward).
func NewFCMFromEnv(value string) (*FCM, error) {
	raw := []byte(strings.TrimSpace(value))
	if len(raw) > 0 && raw[0] != '{' {
		decoded, err := base64.StdEncoding.DecodeString(string(raw))
		if err != nil {
			return nil, errors.New("fcm: FCM_CREDENTIALS_JSON is neither JSON nor base64")
		}
		raw = decoded
	}
	return NewFCM(raw)
}

// NewFCM builds a sender from service-account JSON.
func NewFCM(raw []byte) (*FCM, error) {
	var sa serviceAccount
	if err := json.Unmarshal(raw, &sa); err != nil {
		return nil, fmt.Errorf("fcm: parse credentials: %w", err)
	}
	if sa.Type != "service_account" || sa.ProjectID == "" || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, errors.New("fcm: credentials are not a service-account key")
	}
	key, err := jwt.ParseRSAPrivateKeyFromPEM([]byte(sa.PrivateKey))
	if err != nil {
		return nil, fmt.Errorf("fcm: parse private key: %w", err)
	}
	if sa.TokenURI == "" {
		sa.TokenURI = "https://oauth2.googleapis.com/token"
	}
	return &FCM{
		projectID: sa.ProjectID, clientEmail: sa.ClientEmail, tokenURI: sa.TokenURI, key: key,
		http:     &http.Client{Timeout: 15 * time.Second},
		endpoint: "https://fcm.googleapis.com/v1/projects/" + sa.ProjectID + "/messages:send",
	}, nil
}

func (f *FCM) ProjectID() string { return f.projectID }

// accessToken exchanges a signed JWT for a short-lived OAuth token and caches it.
func (f *FCM) accessToken(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.token != "" && time.Until(f.expiresAt) > 2*time.Minute {
		return f.token, nil
	}
	now := time.Now()
	assertion, err := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss":   f.clientEmail,
		"scope": "https://www.googleapis.com/auth/firebase.messaging",
		"aud":   f.tokenURI,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	}).SignedString(f.key)
	if err != nil {
		return "", err
	}
	form := url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"}, "assertion": {assertion}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := f.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("fcm: oauth: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fcm: oauth status %d: %s", res.StatusCode, truncate(string(body), 300))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" {
		return "", fmt.Errorf("fcm: oauth: unexpected response")
	}
	f.token, f.expiresAt = tok.AccessToken, now.Add(time.Duration(tok.ExpiresIn)*time.Second)
	return f.token, nil
}

func (f *FCM) Push(ctx context.Context, deviceToken string, m PushMessage) error {
	access, err := f.accessToken(ctx)
	if err != nil {
		return err
	}
	aps := map[string]any{"sound": "default"}
	if m.Badge > 0 {
		aps["badge"] = m.Badge
	}
	payload := map[string]any{"message": map[string]any{
		"token":        deviceToken,
		"notification": map[string]string{"title": m.Title, "body": m.Body},
		"data":         m.Data,
		"apns":         map[string]any{"payload": map[string]any{"aps": aps}},
		"android":      map[string]any{"priority": "high"},
	}}
	buf, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.endpoint, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	res, err := f.http.Do(req)
	if err != nil {
		return fmt.Errorf("fcm: send: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusOK {
		return nil
	}
	if invalidTokenResponse(res.StatusCode, body) {
		return ErrInvalidToken
	}
	if res.StatusCode == http.StatusUnauthorized {
		f.mu.Lock()
		f.token = "" // force a new OAuth token next time
		f.mu.Unlock()
	}
	return fmt.Errorf("fcm: status %d: %s", res.StatusCode, truncate(string(body), 300))
}

// invalidTokenResponse recognises FCM's "this token is dead" answers.
func invalidTokenResponse(status int, body []byte) bool {
	var e struct {
		Error struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details []struct {
				ErrorCode string `json:"errorCode"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &e)
	for _, d := range e.Error.Details {
		if d.ErrorCode == "UNREGISTERED" || d.ErrorCode == "SENDER_ID_MISMATCH" {
			return true
		}
	}
	if status == http.StatusNotFound && e.Error.Status == "NOT_FOUND" {
		return true
	}
	return status == http.StatusBadRequest && strings.Contains(strings.ToLower(e.Error.Message), "registration token")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
