package auth

import "time"

// Account statuses (PRD §6.3).
const (
	StatusActive              = "active"
	StatusPendingVerification = "pending_verification"
	StatusSuspended           = "suspended"
	StatusDeactivated         = "deactivated"
	StatusDeletionRequested   = "deletion_requested"
)

// Auth providers.
const (
	ProviderEmail  = "email"
	ProviderGoogle = "google"
	ProviderApple  = "apple"
)

type User struct {
	ID              string
	FullName        string
	Email           *string
	Phone           *string
	AvatarURL       *string
	Role            string
	Status          string
	AuthProvider    string
	EmailVerifiedAt *time.Time
	TermsAcceptedAt *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

func (u *User) EmailVerified() bool { return u.EmailVerifiedAt != nil }

// CanSignIn reports whether the account status permits obtaining new tokens.
func (u *User) CanSignIn() bool {
	return u.Status != StatusSuspended && u.Status != StatusDeactivated
}

type Identity struct {
	ID              string
	UserID          string
	Provider        string
	ProviderSubject string
	Email           *string
	IsPrivateEmail  bool
}

type Session struct {
	ID         string
	UserID     string
	DeviceName *string
	UserAgent  *string
	IPAddress  *string
	CreatedAt  time.Time
	LastUsedAt time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

// refreshTokenRecord joins a refresh token with its session for rotation.
type refreshTokenRecord struct {
	TokenID          string
	TokenRotatedAt   *time.Time
	TokenExpiresAt   time.Time
	SessionID        string
	UserID           string
	SessionRevokedAt *time.Time
	SessionExpiresAt time.Time
}

// sessionAuthState is what the auth middleware needs to accept an access token.
type sessionAuthState struct {
	UserID           string
	SessionRevokedAt *time.Time
	SessionExpiresAt time.Time
	Role             string
	Status           string
	EmailVerified    bool
}

// SessionMeta describes the client creating a session.
type SessionMeta struct {
	DeviceName string
	UserAgent  string
	IPAddress  string
}
