package auth

import (
	"context"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"nexaride-backend/config"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/security"
)

var (
	errInvalidCredentials = apperror.Unauthorized("Invalid email or password")
	errInvalidRefresh     = apperror.Unauthorized("Invalid or expired refresh token")
	errSessionInvalid     = apperror.Unauthorized("Session is no longer valid, please sign in again")
	errAccountInactive    = apperror.Forbidden("This account is suspended or deactivated")
	errEmailNotVerified   = apperror.Forbidden("Please verify your email address. A verification code has been sent to your email.").
				WithCode("EMAIL_NOT_VERIFIED")
	errInvalidOTP     = apperror.BadRequest("Invalid or expired verification code").WithCode("INVALID_OTP")
	errOTPAttempts    = apperror.BadRequest("Too many incorrect attempts. Please request a new code.").WithCode("OTP_ATTEMPTS_EXCEEDED")
	errAlreadyVerfied = apperror.Conflict("This email address is already verified. Please sign in.").WithCode("EMAIL_ALREADY_VERIFIED")
)

const (
	otpLength      = 6
	maxOTPAttempts = 5
)

type Service struct {
	repo   *Repository
	tokens *TokenManager
	google IdentityVerifier
	apple  IdentityVerifier
	mailer *Mailer
	cfg    *config.Config
}

func NewService(repo *Repository, tokens *TokenManager, google, apple IdentityVerifier, mailer *Mailer, cfg *config.Config) *Service {
	return &Service{repo: repo, tokens: tokens, google: google, apple: apple, mailer: mailer, cfg: cfg}
}

func normalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

func (s *Service) hashToken(t string) string { return security.HashToken(t, s.cfg.JWTRefreshSecret) }

// ---------------------------------------------------------------- register / login

// Register creates an unverified account and emails a verification code. No
// tokens are issued until the code is confirmed via VerifyEmail.
func (s *Service) Register(ctx context.Context, req RegisterRequest) (*RegisterResponse, error) {
	fields := map[string][]string{}
	if !req.AcceptedTerms {
		fields["accepted_terms"] = []string{"You must accept the terms and conditions"}
	}
	if problems := security.ValidatePasswordStrength(req.Password); len(problems) > 0 {
		fields["password"] = problems
	}
	if len(fields) > 0 {
		return nil, apperror.Validation(fields)
	}

	email := normalizeEmail(string(req.Email))
	hash, err := security.HashPassword(req.Password)
	if err != nil {
		return nil, apperror.Internal(err)
	}

	now := time.Now()
	var user *User
	err = s.repo.InTx(ctx, func(tx *Repository) error {
		var err error
		user, err = tx.CreateUser(ctx, &User{
			FullName:        strings.TrimSpace(req.FullName),
			Email:           &email,
			Role:            middleware.RoleCustomer, // admin is never assignable here (PRD §2.3)
			Status:          StatusPendingVerification,
			AuthProvider:    ProviderEmail,
			TermsAcceptedAt: &now,
		})
		if errors.Is(err, ErrEmailTaken) {
			return apperror.Conflict("An account with this email already exists")
		}
		if err != nil {
			return err
		}
		if err := tx.SetPasswordHash(ctx, user.ID, hash); err != nil {
			return err
		}
		return notifications.Send(ctx, tx.db, notifications.Message{
			Type: notifications.TypeRegistration, Title: "Welcome to " + s.cfg.AppName,
			Body: "Your account was created. Verify your email to start renting vehicles.",
		}, user.ID)
	})
	if err != nil {
		return nil, err
	}

	if err := s.sendVerificationOTP(ctx, user); err != nil {
		// The account exists; the client can call resend-verification.
		slog.ErrorContext(ctx, "create verification code failed", "error", err)
	}
	return &RegisterResponse{
		User:                 toUserResponse(user),
		VerificationRequired: true,
		CodeExpiresIn:        int(s.cfg.EmailOTPTTL.Seconds()),
		DevVerificationCode:  s.cfg.EmailStaticOTP, // empty (omitted) unless static mode is on
	}, nil
}

func (s *Service) Login(ctx context.Context, req LoginRequest, meta SessionMeta) (*AuthResponse, error) {
	user, err := s.repo.GetUserByEmail(ctx, normalizeEmail(string(req.Email)))
	if errors.Is(err, ErrNotFound) {
		security.BurnPasswordCheck(req.Password) // equalize timing; don't reveal existence
		return nil, errInvalidCredentials
	}
	if err != nil {
		return nil, err
	}

	hash, err := s.repo.GetPasswordHash(ctx, user.ID)
	if errors.Is(err, ErrNotFound) { // social-only account
		security.BurnPasswordCheck(req.Password)
		return nil, errInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	ok, err := security.VerifyPassword(req.Password, hash)
	if err != nil {
		return nil, apperror.Internal(err)
	}
	if !ok {
		return nil, errInvalidCredentials
	}
	// Status is only revealed once the password is proven correct.
	if !user.CanSignIn() {
		return nil, errAccountInactive
	}
	// Email verification is mandatory: send a fresh code and make the client
	// switch to the code-entry screen (code EMAIL_NOT_VERIFIED).
	if !user.EmailVerified() {
		if err := s.sendVerificationOTP(ctx, user); err != nil {
			return nil, err
		}
		return nil, errEmailNotVerified
	}

	var tokens *TokenResponse
	err = s.repo.InTx(ctx, func(tx *Repository) error {
		tokens, err = s.startSession(ctx, tx, user, meta)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &AuthResponse{User: toUserResponse(user), Tokens: *tokens}, nil
}

// ---------------------------------------------------------------- Google / Apple

func (s *Service) GoogleLogin(ctx context.Context, req GoogleAuthRequest, meta SessionMeta) (*AuthResponse, error) {
	ident, err := s.verifyIdentity(ctx, s.google, "Google", req.IDToken, req.Nonce)
	if err != nil {
		return nil, err
	}
	return s.socialLogin(ctx, ProviderGoogle, ident, ident.Name, meta)
}

func (s *Service) AppleLogin(ctx context.Context, req AppleAuthRequest, meta SessionMeta) (*AuthResponse, error) {
	ident, err := s.verifyIdentity(ctx, s.apple, "Apple", req.IdentityToken, req.Nonce)
	if err != nil {
		return nil, err
	}
	return s.socialLogin(ctx, ProviderApple, ident, strings.TrimSpace(req.FullName), meta)
}

func (s *Service) verifyIdentity(ctx context.Context, v IdentityVerifier, name, token, rawNonce string) (*ExternalIdentity, error) {
	if v == nil || !v.Enabled() {
		return nil, apperror.New(http.StatusServiceUnavailable, name+" sign-in is not configured")
	}
	ident, err := v.Verify(ctx, token)
	if err != nil {
		slog.InfoContext(ctx, "identity token rejected", "provider", name, "error", err)
		return nil, apperror.Unauthorized("Invalid " + name + " identity token")
	}
	// Replay protection: if the token is bound to a nonce, the client must prove it knows it.
	if ident.Nonce != "" {
		if rawNonce == "" || !nonceMatches(ident.Nonce, rawNonce) {
			return nil, apperror.Unauthorized("Invalid " + name + " identity token nonce")
		}
	}
	return ident, nil
}

// Apple (and the iOS Google SDK) put SHA-256(rawNonce) in the token; accept that or the raw value.
func nonceMatches(claim, raw string) bool {
	hashed := security.SHA256Hex(raw)
	return subtle.ConstantTimeCompare([]byte(claim), []byte(hashed)) == 1 ||
		subtle.ConstantTimeCompare([]byte(claim), []byte(raw)) == 1
}

func (s *Service) socialLogin(ctx context.Context, provider string, ident *ExternalIdentity, fullName string, meta SessionMeta) (*AuthResponse, error) {
	var email *string
	if e := normalizeEmail(ident.Email); e != "" && ident.EmailVerified {
		email = &e // only trust provider emails the provider has verified
	}

	var resp *AuthResponse
	err := s.repo.InTx(ctx, func(tx *Repository) error {
		user, isNew, err := s.findOrCreateSocialUser(ctx, tx, provider, ident, email, fullName)
		if err != nil {
			return err
		}
		if !user.CanSignIn() {
			return errAccountInactive
		}
		tokens, err := s.startSession(ctx, tx, user, meta)
		if err != nil {
			return err
		}
		resp = &AuthResponse{User: toUserResponse(user), Tokens: *tokens, IsNewUser: isNew}
		return nil
	})
	return resp, err
}

func (s *Service) findOrCreateSocialUser(ctx context.Context, tx *Repository, provider string, ident *ExternalIdentity, email *string, fullName string) (*User, bool, error) {
	// 1. Known identity -> its user (identified by the provider's stable subject, not email).
	existing, err := tx.GetIdentity(ctx, provider, ident.Subject)
	switch {
	case err == nil:
		if err := tx.TouchIdentity(ctx, existing.ID, email); err != nil {
			return nil, false, err
		}
		user, err := tx.GetUserByID(ctx, existing.UserID)
		if errors.Is(err, ErrNotFound) {
			return nil, false, errAccountInactive // identity of a deleted user
		}
		return user, false, err
	case !errors.Is(err, ErrNotFound):
		return nil, false, err
	}

	newIdentity := &Identity{Provider: provider, ProviderSubject: ident.Subject, Email: email, IsPrivateEmail: ident.IsPrivateEmail}

	// 2. Verified email matches an existing account -> link it.
	if email != nil {
		user, err := tx.GetUserByEmail(ctx, *email)
		if err == nil {
			if !user.EmailVerified() {
				// Account-takeover guard: someone may have registered this email without
				// owning it. The provider proved ownership, so drop the unproven password
				// and sessions, then mark the email verified.
				if err := tx.DeleteCredentials(ctx, user.ID); err != nil {
					return nil, false, err
				}
				if err := tx.RevokeAllSessions(ctx, user.ID, "email_claimed_by_"+provider); err != nil {
					return nil, false, err
				}
				if err := tx.MarkEmailVerified(ctx, user.ID); err != nil {
					return nil, false, err
				}
				if user, err = tx.GetUserByID(ctx, user.ID); err != nil {
					return nil, false, err
				}
			}
			newIdentity.UserID = user.ID
			return user, false, tx.CreateIdentity(ctx, newIdentity)
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, false, err
		}
	}

	// 3. New user.
	now := time.Now()
	u := &User{
		FullName:     displayName(fullName, email),
		Email:        email,
		Role:         middleware.RoleCustomer,
		Status:       StatusActive,
		AuthProvider: provider,
	}
	if email != nil {
		u.EmailVerifiedAt = &now
	}
	user, err := tx.CreateUser(ctx, u)
	if err != nil {
		return nil, false, err
	}
	newIdentity.UserID = user.ID
	return user, true, tx.CreateIdentity(ctx, newIdentity)
}

func displayName(name string, email *string) string {
	if name = strings.TrimSpace(name); name != "" {
		return name
	}
	if email != nil && !strings.HasSuffix(*email, "@privaterelay.appleid.com") {
		local, _, _ := strings.Cut(*email, "@")
		return local
	}
	return "NexaRide User"
}

// ---------------------------------------------------------------- sessions

// startSession creates a session with its first refresh token and an access token.
func (s *Service) startSession(ctx context.Context, tx *Repository, user *User, meta SessionMeta) (*TokenResponse, error) {
	refreshExp := time.Now().Add(s.cfg.RefreshTokenExpiry)
	sessionID, err := tx.CreateSession(ctx, user.ID, meta, refreshExp)
	if err != nil {
		return nil, err
	}
	return s.issueTokens(ctx, tx, user.ID, user.Role, sessionID, refreshExp)
}

func (s *Service) issueTokens(ctx context.Context, tx *Repository, userID, role, sessionID string, refreshExp time.Time) (*TokenResponse, error) {
	refresh, err := security.NewOpaqueToken()
	if err != nil {
		return nil, err
	}
	if err := tx.CreateRefreshToken(ctx, sessionID, s.hashToken(refresh), refreshExp); err != nil {
		return nil, err
	}
	access, accessExp, err := s.tokens.Issue(userID, sessionID, role)
	if err != nil {
		return nil, err
	}
	return &TokenResponse{
		AccessToken:           access,
		RefreshToken:          refresh,
		TokenType:             "Bearer",
		ExpiresIn:             int(s.cfg.AccessTokenExpiry.Seconds()),
		AccessTokenExpiresAt:  accessExp,
		RefreshTokenExpiresAt: refreshExp,
	}, nil
}

// Refresh rotates a refresh token. Presenting an already-rotated token is
// treated as theft and revokes the whole session (PRD §5.6).
func (s *Service) Refresh(ctx context.Context, raw string) (*TokenResponse, error) {
	var (
		tokens        *TokenResponse
		reuseDetected bool
	)
	err := s.repo.InTx(ctx, func(tx *Repository) error {
		rec, err := tx.LockRefreshToken(ctx, s.hashToken(raw))
		if errors.Is(err, ErrNotFound) {
			return errInvalidRefresh
		}
		if err != nil {
			return err
		}
		now := time.Now()
		if rec.TokenRotatedAt != nil {
			reuseDetected = true
			_, err := tx.RevokeSession(ctx, rec.UserID, rec.SessionID, "refresh_token_reuse")
			return err // commit the revocation
		}
		if rec.SessionRevokedAt != nil || now.After(rec.SessionExpiresAt) || now.After(rec.TokenExpiresAt) {
			return errInvalidRefresh
		}

		user, err := tx.GetUserByID(ctx, rec.UserID)
		if errors.Is(err, ErrNotFound) {
			return errInvalidRefresh
		}
		if err != nil {
			return err
		}
		if !user.CanSignIn() {
			return errAccountInactive
		}

		if err := tx.MarkRefreshTokenRotated(ctx, rec.TokenID); err != nil {
			return err
		}
		refreshExp := now.Add(s.cfg.RefreshTokenExpiry) // sliding session expiry
		if err := tx.ExtendSession(ctx, rec.SessionID, refreshExp); err != nil {
			return err
		}
		tokens, err = s.issueTokens(ctx, tx, user.ID, user.Role, rec.SessionID, refreshExp)
		return err
	})
	if err != nil {
		return nil, err
	}
	if reuseDetected {
		slog.WarnContext(ctx, "refresh token reuse detected; session revoked")
		return nil, errSessionInvalid
	}
	return tokens, nil
}

func (s *Service) Logout(ctx context.Context, p *middleware.Principal) error {
	_, err := s.repo.RevokeSession(ctx, p.UserID, p.SessionID, "logout")
	return err
}

func (s *Service) LogoutAll(ctx context.Context, p *middleware.Principal) error {
	return s.repo.RevokeAllSessions(ctx, p.UserID, "logout_all")
}

func (s *Service) ListSessions(ctx context.Context, p *middleware.Principal) ([]SessionResponse, error) {
	sessions, err := s.repo.ListActiveSessions(ctx, p.UserID)
	if err != nil {
		return nil, err
	}
	out := make([]SessionResponse, 0, len(sessions))
	for _, ss := range sessions {
		out = append(out, SessionResponse{
			ID: ss.ID, DeviceName: ss.DeviceName, UserAgent: ss.UserAgent, IPAddress: ss.IPAddress,
			CreatedAt: ss.CreatedAt, LastUsedAt: ss.LastUsedAt, ExpiresAt: ss.ExpiresAt,
			Current: ss.ID == p.SessionID,
		})
	}
	return out, nil
}

// RevokeSession revokes one of the caller's own sessions (ownership enforced in SQL).
func (s *Service) RevokeSession(ctx context.Context, p *middleware.Principal, sessionID string) error {
	ok, err := s.repo.RevokeSession(ctx, p.UserID, sessionID, "revoked_by_user")
	if err != nil {
		return err
	}
	if !ok {
		return apperror.NotFound("Session not found")
	}
	return nil
}

// Authenticate implements middleware.Authenticator. Besides the JWT it checks the
// session and account in the database, so logout and suspension take effect immediately.
func (s *Service) Authenticate(ctx context.Context, raw string) (*middleware.Principal, error) {
	claims, err := s.tokens.Parse(raw)
	if err != nil {
		return nil, apperror.Unauthorized("Invalid or expired access token")
	}
	st, err := s.repo.GetSessionAuthState(ctx, claims.SessionID)
	if errors.Is(err, ErrNotFound) {
		return nil, errSessionInvalid
	}
	if err != nil {
		return nil, apperror.Internal(err)
	}
	if st.UserID != claims.Subject || st.SessionRevokedAt != nil || time.Now().After(st.SessionExpiresAt) {
		return nil, errSessionInvalid
	}
	if st.Status == StatusSuspended || st.Status == StatusDeactivated {
		return nil, errAccountInactive
	}
	return &middleware.Principal{
		UserID:        st.UserID,
		SessionID:     claims.SessionID,
		Role:          st.Role, // from DB, so role changes apply without re-login
		EmailVerified: st.EmailVerified,
	}, nil
}

// ---------------------------------------------------------------- email verification

// VerifyEmail checks the emailed code; on success the account is activated
// and the user is signed in (tokens returned), so they can continue in the app.
func (s *Service) VerifyEmail(ctx context.Context, req VerifyEmailRequest, meta SessionMeta) (*AuthResponse, error) {
	user, err := s.repo.GetUserByEmail(ctx, normalizeEmail(string(req.Email)))
	if errors.Is(err, ErrNotFound) {
		return nil, errInvalidOTP // same answer as a wrong code
	}
	if err != nil {
		return nil, err
	}
	if !user.CanSignIn() {
		return nil, errAccountInactive
	}
	if user.EmailVerified() {
		return nil, errAlreadyVerfied
	}

	// Failed attempts must be committed, so the transaction reports an outcome
	// instead of returning an error (which would roll back the counter).
	var (
		outcome *apperror.Error
		resp    *AuthResponse
	)
	err = s.repo.InTx(ctx, func(tx *Repository) error {
		otp, err := tx.LockActiveEmailOTP(ctx, user.ID)
		if errors.Is(err, ErrNotFound) {
			outcome = errInvalidOTP
			return nil
		}
		if err != nil {
			return err
		}
		if otp.Attempts >= maxOTPAttempts {
			outcome = errOTPAttempts
			return tx.MarkEmailOTPUsed(ctx, otp.ID)
		}
		if subtle.ConstantTimeCompare([]byte(otp.CodeHash), []byte(s.hashOTP(user.ID, req.Code))) != 1 {
			if err := tx.IncrementEmailOTPAttempts(ctx, otp.ID); err != nil {
				return err
			}
			outcome = errInvalidOTP
			if otp.Attempts+1 >= maxOTPAttempts {
				outcome = errOTPAttempts
				return tx.MarkEmailOTPUsed(ctx, otp.ID)
			}
			return nil
		}

		if err := tx.MarkEmailOTPUsed(ctx, otp.ID); err != nil {
			return err
		}
		if err := tx.MarkEmailVerified(ctx, user.ID); err != nil {
			return err
		}
		if err := notifications.Send(ctx, tx.db, notifications.Message{
			Type: notifications.TypeEmailVerified, Title: "Email verified",
			Body: "Your email is verified. You can now book vehicles on " + s.cfg.AppName + ".",
		}, user.ID); err != nil {
			return err
		}
		verified, err := tx.GetUserByID(ctx, user.ID)
		if err != nil {
			return err
		}
		tokens, err := s.startSession(ctx, tx, verified, meta)
		if err != nil {
			return err
		}
		resp = &AuthResponse{User: toUserResponse(verified), Tokens: *tokens}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if outcome != nil {
		return nil, outcome
	}
	return resp, nil
}

// ResendVerification always succeeds from the caller's view, to avoid email enumeration.
func (s *Service) ResendVerification(ctx context.Context, rawEmail string) error {
	user, err := s.repo.GetUserByEmail(ctx, normalizeEmail(rawEmail))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if user.EmailVerified() || !user.CanSignIn() {
		return nil
	}
	return s.sendVerificationOTP(ctx, user)
}

// ---------------------------------------------------------------- password reset

// ForgotPassword always succeeds from the caller's view, to avoid email enumeration.
func (s *Service) ForgotPassword(ctx context.Context, rawEmail string) error {
	email := normalizeEmail(rawEmail)
	user, err := s.repo.GetUserByEmail(ctx, email)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !user.CanSignIn() {
		return nil
	}

	var token string
	err = s.repo.InTx(ctx, func(tx *Repository) error {
		if err := tx.InvalidateOneTimeTokens(ctx, tablePasswordResets, user.ID); err != nil {
			return err
		}
		token, err = s.createOneTimeToken(ctx, tx, tablePasswordResets, user.ID, s.cfg.PasswordResetTTL)
		return err
	})
	if err != nil {
		return err
	}
	link := s.cfg.AppBaseURL + "/reset-password?token=" + url.QueryEscape(token)
	s.sendAsync(ctx, "password reset", func(ctx context.Context) error {
		return s.mailer.SendPasswordReset(ctx, email, user.FullName, link)
	})
	return nil
}

func (s *Service) ResetPassword(ctx context.Context, req ResetPasswordRequest) error {
	if problems := security.ValidatePasswordStrength(req.Password); len(problems) > 0 {
		return apperror.Validation(map[string][]string{"password": problems})
	}
	hash, err := security.HashPassword(req.Password)
	if err != nil {
		return apperror.Internal(err)
	}
	return s.repo.InTx(ctx, func(tx *Repository) error {
		userID, err := tx.ConsumeOneTimeToken(ctx, tablePasswordResets, s.hashToken(req.Token))
		if errors.Is(err, ErrNotFound) {
			return apperror.BadRequest("Invalid or expired password reset token")
		}
		if err != nil {
			return err
		}
		if err := tx.SetPasswordHash(ctx, userID, hash); err != nil {
			return err
		}
		// Receiving the reset email proves ownership of the address.
		if err := tx.MarkEmailVerified(ctx, userID); err != nil {
			return err
		}
		return tx.RevokeAllSessions(ctx, userID, "password_reset")
	})
}

// ---------------------------------------------------------------- helpers

func (s *Service) createOneTimeToken(ctx context.Context, tx *Repository, t oneTimeTable, userID string, ttl time.Duration) (string, error) {
	token, err := security.NewOpaqueToken()
	if err != nil {
		return "", err
	}
	return token, tx.CreateOneTimeToken(ctx, t, userID, s.hashToken(token), time.Now().Add(ttl))
}

// hashOTP keys the hash by user, so identical codes for different users differ.
func (s *Service) hashOTP(userID, code string) string {
	return s.hashToken(userID + ":" + code)
}

// sendVerificationOTP replaces any outstanding code with a new one and emails it.
// Within the cooldown window it does nothing, so the endpoint cannot be used to
// flood an inbox.
func (s *Service) sendVerificationOTP(ctx context.Context, user *User) error {
	if user.Email == nil {
		return nil
	}
	var code string
	err := s.repo.InTx(ctx, func(tx *Repository) error {
		last, err := tx.LastActiveEmailOTPSentAt(ctx, user.ID)
		if err == nil && time.Since(last) < s.cfg.EmailOTPCooldown {
			return nil // a usable code was just sent; keep it
		}
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err := tx.InvalidateOneTimeTokens(ctx, tableEmailVerifications, user.ID); err != nil {
			return err
		}
		if s.cfg.EmailStaticOTP != "" {
			code = s.cfg.EmailStaticOTP // development dummy mode
		} else if code, err = security.NewNumericCode(otpLength); err != nil {
			return err
		}
		return tx.CreateEmailOTP(ctx, user.ID, s.hashOTP(user.ID, code), time.Now().Add(s.cfg.EmailOTPTTL))
	})
	if err != nil || code == "" {
		return err
	}
	to, name, ttl := *user.Email, user.FullName, s.cfg.EmailOTPTTL
	s.sendAsync(ctx, "verification code", func(ctx context.Context) error {
		return s.mailer.SendVerificationOTP(ctx, to, name, code, ttl)
	})
	return nil
}

// sendAsync delivers email in the background so slow SMTP servers don't delay
// API responses. Failures are logged; users can request another email.
func (s *Service) sendAsync(ctx context.Context, kind string, send func(context.Context) error) {
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		if err := send(ctx); err != nil {
			slog.ErrorContext(ctx, "send email failed", "kind", kind, "error", err)
		}
	}()
}
