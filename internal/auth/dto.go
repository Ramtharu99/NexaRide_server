package auth

import (
	"encoding/json"
	"strings"
	"time"
)

// EmailAddress trims and lower-cases itself while decoding, so normalization
// (PRD §5.2) happens before the "email" format validation runs.
type EmailAddress string

func (e *EmailAddress) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*e = EmailAddress(strings.ToLower(strings.TrimSpace(s)))
	return nil
}

// ---- requests ----

type RegisterRequest struct {
	FullName        string       `json:"full_name" binding:"required,min=2,max=100"`
	Email           EmailAddress `json:"email" binding:"required,email,max=254"`
	Password        string       `json:"password" binding:"required"`
	ConfirmPassword string       `json:"confirm_password" binding:"required,eqfield=Password"`
	AcceptedTerms   bool         `json:"accepted_terms"`
	DeviceName      string       `json:"device_name" binding:"omitempty,max=100"`
}

type LoginRequest struct {
	Email      EmailAddress `json:"email" binding:"required,email,max=254"`
	Password   string       `json:"password" binding:"required,max=128"`
	DeviceName string       `json:"device_name" binding:"omitempty,max=100"`
}

type GoogleAuthRequest struct {
	IDToken    string `json:"id_token" binding:"required"`
	Nonce      string `json:"nonce" binding:"omitempty,max=256"` // raw nonce, if the client set one
	DeviceName string `json:"device_name" binding:"omitempty,max=100"`
}

type AppleAuthRequest struct {
	IdentityToken string `json:"identity_token" binding:"required"`
	Nonce         string `json:"nonce" binding:"omitempty,max=256"` // raw nonce; Apple's token holds its SHA-256
	// Apple sends the user's name only on the first authorization; the client must forward it.
	FullName   string `json:"full_name" binding:"omitempty,max=100"`
	DeviceName string `json:"device_name" binding:"omitempty,max=100"`
}

type RefreshRequest struct {
	RefreshToken string `json:"refresh_token" binding:"required,max=256"`
}

type EmailRequest struct {
	Email EmailAddress `json:"email" binding:"required,email,max=254"`
}

type VerifyEmailRequest struct {
	Email      EmailAddress `json:"email" binding:"required,email,max=254"`
	Code       string       `json:"code" binding:"required,len=6,numeric"`
	DeviceName string       `json:"device_name" binding:"omitempty,max=100"`
}

type ResetPasswordRequest struct {
	Token           string `json:"token" binding:"required,max=256"`
	Password        string `json:"password" binding:"required"`
	ConfirmPassword string `json:"confirm_password" binding:"required,eqfield=Password"`
}

// ---- responses ----

type UserResponse struct {
	ID            string    `json:"id"`
	FullName      string    `json:"full_name"`
	Email         *string   `json:"email"`
	Phone         *string   `json:"phone"`
	AvatarURL     *string   `json:"avatar_url"`
	Role          string    `json:"role"`
	Status        string    `json:"status"`
	EmailVerified bool      `json:"email_verified"`
	AuthProvider  string    `json:"auth_provider"`
	CreatedAt     time.Time `json:"created_at"`
}

func toUserResponse(u *User) UserResponse {
	return UserResponse{
		ID: u.ID, FullName: u.FullName, Email: u.Email, Phone: u.Phone, AvatarURL: u.AvatarURL,
		Role: u.Role, Status: u.Status, EmailVerified: u.EmailVerified(),
		AuthProvider: u.AuthProvider, CreatedAt: u.CreatedAt,
	}
}

type TokenResponse struct {
	AccessToken           string    `json:"access_token"`
	RefreshToken          string    `json:"refresh_token"`
	TokenType             string    `json:"token_type"`
	ExpiresIn             int       `json:"expires_in"` // access token lifetime, seconds
	AccessTokenExpiresAt  time.Time `json:"access_token_expires_at"`
	RefreshTokenExpiresAt time.Time `json:"refresh_token_expires_at"`
}

type AuthResponse struct {
	User      UserResponse  `json:"user"`
	Tokens    TokenResponse `json:"tokens"`
	IsNewUser bool          `json:"is_new_user"`
}

type RegisterResponse struct {
	User                 UserResponse `json:"user"`
	VerificationRequired bool         `json:"verification_required"`
	CodeExpiresIn        int          `json:"code_expires_in"` // seconds
	// Only present in development when EMAIL_STATIC_OTP is set.
	DevVerificationCode string `json:"dev_verification_code,omitempty"`
}

type SessionResponse struct {
	ID         string    `json:"id"`
	DeviceName *string   `json:"device_name"`
	UserAgent  *string   `json:"user_agent"`
	IPAddress  *string   `json:"ip_address"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	Current    bool      `json:"current"`
}
