package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/database"
)

var (
	ErrNotFound   = errors.New("not found")
	ErrEmailTaken = errors.New("email already registered")
)

type Repository struct {
	db   database.DBTX
	pool *pgxpool.Pool
}

func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{db: pool, pool: pool}
}

// InTx runs fn with a repository bound to a single transaction.
func (r *Repository) InTx(ctx context.Context, fn func(tx *Repository) error) error {
	return database.WithTx(ctx, r.pool, func(tx pgx.Tx) error {
		return fn(&Repository{db: tx, pool: r.pool})
	})
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ---- users ----

const userColumns = `id, full_name, email, phone, avatar_url, role, status, auth_provider,
	email_verified_at, terms_accepted_at, created_at, updated_at`

func scanUser(row pgx.Row) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.FullName, &u.Email, &u.Phone, &u.AvatarURL, &u.Role, &u.Status,
		&u.AuthProvider, &u.EmailVerifiedAt, &u.TermsAcceptedAt, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &u, nil
}

func (r *Repository) CreateUser(ctx context.Context, u *User) (*User, error) {
	row := r.db.QueryRow(ctx, `
		INSERT INTO users (full_name, email, role, status, auth_provider, email_verified_at, terms_accepted_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		RETURNING `+userColumns,
		u.FullName, u.Email, u.Role, u.Status, u.AuthProvider, u.EmailVerifiedAt, u.TermsAcceptedAt)
	created, err := scanUser(row)
	if isUniqueViolation(err) {
		return nil, ErrEmailTaken
	}
	return created, err
}

func (r *Repository) GetUserByID(ctx context.Context, id string) (*User, error) {
	return scanUser(r.db.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE id = $1 AND deleted_at IS NULL`, id))
}

func (r *Repository) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return scanUser(r.db.QueryRow(ctx,
		`SELECT `+userColumns+` FROM users WHERE email = $1 AND deleted_at IS NULL`, email))
}

// MarkEmailVerified sets the verification timestamp and activates pending accounts.
func (r *Repository) MarkEmailVerified(ctx context.Context, userID string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE users SET
			email_verified_at = COALESCE(email_verified_at, now()),
			status = CASE WHEN status = 'pending_verification' THEN 'active' ELSE status END,
			updated_at = now()
		WHERE id = $1`, userID)
	return err
}

// ---- credentials ----

func (r *Repository) GetPasswordHash(ctx context.Context, userID string) (string, error) {
	var hash string
	err := r.db.QueryRow(ctx, `SELECT password_hash FROM user_credentials WHERE user_id = $1`, userID).Scan(&hash)
	return hash, notFound(err)
}

func (r *Repository) SetPasswordHash(ctx context.Context, userID, hash string) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO user_credentials (user_id, password_hash) VALUES ($1, $2)
		ON CONFLICT (user_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, password_changed_at = now()`,
		userID, hash)
	return err
}

func (r *Repository) DeleteCredentials(ctx context.Context, userID string) error {
	_, err := r.db.Exec(ctx, `DELETE FROM user_credentials WHERE user_id = $1`, userID)
	return err
}

// ---- identities ----

func (r *Repository) GetIdentity(ctx context.Context, provider, subject string) (*Identity, error) {
	var id Identity
	err := r.db.QueryRow(ctx, `
		SELECT id, user_id, provider, provider_subject, email, is_private_email
		FROM user_identities WHERE provider = $1 AND provider_subject = $2`, provider, subject).
		Scan(&id.ID, &id.UserID, &id.Provider, &id.ProviderSubject, &id.Email, &id.IsPrivateEmail)
	if err != nil {
		return nil, notFound(err)
	}
	return &id, nil
}

func (r *Repository) CreateIdentity(ctx context.Context, id *Identity) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO user_identities (user_id, provider, provider_subject, email, is_private_email)
		VALUES ($1, $2, $3, $4, $5)`,
		id.UserID, id.Provider, id.ProviderSubject, id.Email, id.IsPrivateEmail)
	return err
}

func (r *Repository) TouchIdentity(ctx context.Context, id string, email *string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE user_identities SET last_used_at = now(), email = COALESCE($2, email) WHERE id = $1`, id, email)
	return err
}

// ---- sessions & refresh tokens ----

func (r *Repository) CreateSession(ctx context.Context, userID string, meta SessionMeta, expiresAt time.Time) (string, error) {
	var id string
	err := r.db.QueryRow(ctx, `
		INSERT INTO user_sessions (user_id, device_name, user_agent, ip_address, expires_at)
		VALUES ($1, NULLIF($2, ''), NULLIF($3, ''), NULLIF($4, ''), $5)
		RETURNING id`,
		userID, meta.DeviceName, meta.UserAgent, meta.IPAddress, expiresAt).Scan(&id)
	return id, err
}

func (r *Repository) CreateRefreshToken(ctx context.Context, sessionID, tokenHash string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO session_refresh_tokens (session_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		sessionID, tokenHash, expiresAt)
	return err
}

// LockRefreshToken loads a refresh token and its session, locking both rows.
func (r *Repository) LockRefreshToken(ctx context.Context, tokenHash string) (*refreshTokenRecord, error) {
	var rec refreshTokenRecord
	err := r.db.QueryRow(ctx, `
		SELECT t.id, t.rotated_at, t.expires_at, s.id, s.user_id, s.revoked_at, s.expires_at
		FROM session_refresh_tokens t
		JOIN user_sessions s ON s.id = t.session_id
		WHERE t.token_hash = $1
		FOR UPDATE OF t, s`, tokenHash).
		Scan(&rec.TokenID, &rec.TokenRotatedAt, &rec.TokenExpiresAt,
			&rec.SessionID, &rec.UserID, &rec.SessionRevokedAt, &rec.SessionExpiresAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &rec, nil
}

func (r *Repository) MarkRefreshTokenRotated(ctx context.Context, tokenID string) error {
	_, err := r.db.Exec(ctx, `UPDATE session_refresh_tokens SET rotated_at = now() WHERE id = $1`, tokenID)
	return err
}

func (r *Repository) ExtendSession(ctx context.Context, sessionID string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx, `
		UPDATE user_sessions SET last_used_at = now(), expires_at = $2 WHERE id = $1`, sessionID, expiresAt)
	return err
}

// RevokeSession revokes one of the user's sessions; it reports whether a live session was revoked.
func (r *Repository) RevokeSession(ctx context.Context, userID, sessionID, reason string) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE user_sessions SET revoked_at = now(), revoked_reason = $3
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`, sessionID, userID, reason)
	return tag.RowsAffected() > 0, err
}

func (r *Repository) RevokeAllSessions(ctx context.Context, userID, reason string) error {
	_, err := r.db.Exec(ctx, `
		UPDATE user_sessions SET revoked_at = now(), revoked_reason = $2
		WHERE user_id = $1 AND revoked_at IS NULL`, userID, reason)
	return err
}

func (r *Repository) ListActiveSessions(ctx context.Context, userID string) ([]Session, error) {
	rows, err := r.db.Query(ctx, `
		SELECT id, user_id, device_name, user_agent, ip_address, created_at, last_used_at, expires_at, revoked_at
		FROM user_sessions
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
		ORDER BY last_used_at DESC`, userID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Session, error) {
		var s Session
		err := row.Scan(&s.ID, &s.UserID, &s.DeviceName, &s.UserAgent, &s.IPAddress,
			&s.CreatedAt, &s.LastUsedAt, &s.ExpiresAt, &s.RevokedAt)
		return s, err
	})
}

func (r *Repository) GetSessionAuthState(ctx context.Context, sessionID string) (*sessionAuthState, error) {
	var st sessionAuthState
	err := r.db.QueryRow(ctx, `
		SELECT u.id, s.revoked_at, s.expires_at, u.role, u.status, u.email_verified_at IS NOT NULL
		FROM user_sessions s
		JOIN users u ON u.id = s.user_id AND u.deleted_at IS NULL
		WHERE s.id = $1`, sessionID).
		Scan(&st.UserID, &st.SessionRevokedAt, &st.SessionExpiresAt, &st.Role, &st.Status, &st.EmailVerified)
	if err != nil {
		return nil, notFound(err)
	}
	return &st, nil
}

// ---- email verification OTPs ----

type emailOTP struct {
	ID        string
	CodeHash  string
	Attempts  int
	ExpiresAt time.Time
}

func (r *Repository) CreateEmailOTP(ctx context.Context, userID, codeHash string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO email_verifications (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, codeHash, expiresAt)
	return err
}

// LockActiveEmailOTP returns the user's newest unused, unexpired code, row-locked.
func (r *Repository) LockActiveEmailOTP(ctx context.Context, userID string) (*emailOTP, error) {
	var o emailOTP
	err := r.db.QueryRow(ctx, `
		SELECT id, token_hash, attempts, expires_at FROM email_verifications
		WHERE user_id = $1 AND used_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC LIMIT 1
		FOR UPDATE`, userID).Scan(&o.ID, &o.CodeHash, &o.Attempts, &o.ExpiresAt)
	if err != nil {
		return nil, notFound(err)
	}
	return &o, nil
}

func (r *Repository) IncrementEmailOTPAttempts(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx, `UPDATE email_verifications SET attempts = attempts + 1 WHERE id = $1`, id)
	return err
}

func (r *Repository) MarkEmailOTPUsed(ctx context.Context, id string) error {
	_, err := r.db.Exec(ctx, `UPDATE email_verifications SET used_at = now() WHERE id = $1`, id)
	return err
}

// LastActiveEmailOTPSentAt returns when the user's newest still-usable code was
// created. Used or locked-out codes are ignored, so a new one can be sent at once.
func (r *Repository) LastActiveEmailOTPSentAt(ctx context.Context, userID string) (time.Time, error) {
	var t time.Time
	err := r.db.QueryRow(ctx, `
		SELECT created_at FROM email_verifications
		WHERE user_id = $1 AND used_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC LIMIT 1`, userID).Scan(&t)
	return t, notFound(err)
}

// ---- one-time tokens (email verification / password reset) ----

// oneTimeTable restricts table names interpolated into SQL to a fixed set.
type oneTimeTable string

const (
	tableEmailVerifications oneTimeTable = "email_verifications"
	tablePasswordResets     oneTimeTable = "password_resets"
)

func (r *Repository) CreateOneTimeToken(ctx context.Context, t oneTimeTable, userID, tokenHash string, expiresAt time.Time) error {
	_, err := r.db.Exec(ctx,
		`INSERT INTO `+string(t)+` (user_id, token_hash, expires_at) VALUES ($1, $2, $3)`,
		userID, tokenHash, expiresAt)
	return err
}

// ConsumeOneTimeToken atomically marks a valid token used and returns its user ID.
func (r *Repository) ConsumeOneTimeToken(ctx context.Context, t oneTimeTable, tokenHash string) (string, error) {
	var userID string
	err := r.db.QueryRow(ctx, `
		UPDATE `+string(t)+` SET used_at = now()
		WHERE token_hash = $1 AND used_at IS NULL AND expires_at > now()
		RETURNING user_id`, tokenHash).Scan(&userID)
	return userID, notFound(err)
}

// InvalidateOneTimeTokens expires all outstanding tokens of a kind for a user.
func (r *Repository) InvalidateOneTimeTokens(ctx context.Context, t oneTimeTable, userID string) error {
	_, err := r.db.Exec(ctx,
		`UPDATE `+string(t)+` SET used_at = now() WHERE user_id = $1 AND used_at IS NULL`, userID)
	return err
}
