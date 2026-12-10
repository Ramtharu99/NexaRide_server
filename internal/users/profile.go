package users

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/security"
	"nexaride-backend/pkg/storage"
	"nexaride-backend/pkg/validator"
)

// Profile operations for the signed-in user (PRD §6.2, §21.2).

const maxAvatarBytes = 5 << 20

// MaxAvatarUploadBytes bounds the avatar upload request.
const MaxAvatarUploadBytes = maxAvatarBytes + (1 << 20)

var phonePattern = regexp.MustCompile(`^\+?[0-9]{7,15}$`)

type Profile struct {
	ID             string    `json:"id"`
	FullName       string    `json:"full_name"`
	Email          *string   `json:"email"`
	Phone          *string   `json:"phone"`
	AvatarURL      *string   `json:"avatar_url"`
	Role           string    `json:"role"`
	Status         string    `json:"status"`
	EmailVerified  bool      `json:"email_verified"`
	AuthProvider   string    `json:"auth_provider"`
	HasPassword    bool      `json:"has_password"` // false for Google/Apple-only accounts
	ProviderStatus *string   `json:"provider_status"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type UpdateProfileRequest struct {
	FullName *string `json:"full_name" binding:"omitempty,min=2,max=100"`
	Phone    *string `json:"phone" binding:"omitempty,max=20"` // "" removes it
}

type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password" binding:"omitempty,max=128"` // required if the account has a password
	NewPassword     string `json:"new_password" binding:"required,max=128"`
}

type DeleteAccountRequest struct {
	Password *string `json:"password" binding:"omitempty,max=128"` // required if the account has a password
	Reason   *string `json:"reason" binding:"omitempty,max=500"`
}

type ProfileService struct {
	db    *pgxpool.Pool
	store storage.Storage
}

func NewProfileService(db *pgxpool.Pool, store storage.Storage) *ProfileService {
	return &ProfileService{db: db, store: store}
}

func (s *ProfileService) Get(ctx context.Context, p *middleware.Principal) (*Profile, error) {
	var pr Profile
	err := s.db.QueryRow(ctx, `
		SELECT u.id, u.full_name, u.email, u.phone, u.avatar_url, u.role, u.status, u.email_verified_at IS NOT NULL,
		       u.auth_provider, c.user_id IS NOT NULL, pp.status, u.created_at, u.updated_at
		FROM users u
		LEFT JOIN user_credentials c ON c.user_id = u.id
		LEFT JOIN provider_profiles pp ON pp.user_id = u.id
		WHERE u.id = $1 AND u.deleted_at IS NULL`, p.UserID).
		Scan(&pr.ID, &pr.FullName, &pr.Email, &pr.Phone, &pr.AvatarURL, &pr.Role, &pr.Status, &pr.EmailVerified,
			&pr.AuthProvider, &pr.HasPassword, &pr.ProviderStatus, &pr.CreatedAt, &pr.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &pr, err
}

func (s *ProfileService) Update(ctx context.Context, p *middleware.Principal, req UpdateProfileRequest) (*Profile, error) {
	fields := map[string][]string{}
	var name, phone *string
	clearPhone := false
	if req.FullName != nil {
		n := strings.Join(strings.Fields(*req.FullName), " ")
		if len([]rune(n)) < 2 {
			fields["full_name"] = []string{"Must be at least 2 characters"}
		}
		name = &n
	}
	if req.Phone != nil {
		ph := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(*req.Phone))
		switch {
		case ph == "":
			clearPhone = true
		case !phonePattern.MatchString(ph):
			fields["phone"] = []string{"Must be a valid phone number"}
		default:
			phone = &ph
		}
	}
	if len(fields) > 0 {
		return nil, apperror.Validation(fields)
	}
	if _, err := s.db.Exec(ctx, `UPDATE users SET
		full_name = COALESCE($2, full_name),
		phone = CASE WHEN $4 THEN NULL ELSE COALESCE($3, phone) END,
		updated_at = now() WHERE id = $1`, p.UserID, name, phone, clearPhone); err != nil {
		return nil, err
	}
	return s.Get(ctx, p)
}

// UploadAvatar stores a profile image (JPEG/PNG/WebP, max 5 MB) and replaces the old one.
func (s *ProfileService) UploadAvatar(ctx context.Context, p *middleware.Principal, fh *multipart.FileHeader) (*Profile, error) {
	if fh == nil {
		return nil, apperror.Validation(map[string][]string{"avatar": {"Attach an image"}})
	}
	if fh.Size > maxAvatarBytes {
		return nil, apperror.Validation(map[string][]string{"avatar": {"Image is larger than 5 MB"}})
	}
	f, err := fh.Open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sniffed, err := storage.Sniff(f)
	if err != nil {
		return nil, err
	}
	kind, ok := storage.ImageKind(sniffed)
	if !ok {
		return nil, apperror.Validation(map[string][]string{"avatar": {"Unsupported image type " + sniffed + "; allowed: JPEG, PNG, WebP"}})
	}
	key := storage.NewKey("avatars/"+p.UserID, kind.Ext)
	if err := s.store.Put(ctx, storage.Public, key, io.LimitReader(f, maxAvatarBytes+1)); err != nil {
		return nil, err
	}
	var old *string
	err = s.db.QueryRow(ctx, `UPDATE users u SET avatar_url = $2, updated_at = now()
		FROM (SELECT avatar_url FROM users WHERE id = $1) prev WHERE u.id = $1 RETURNING prev.avatar_url`,
		p.UserID, s.store.PublicURL(key)).Scan(&old)
	if err != nil {
		_ = s.store.Delete(ctx, storage.Public, key)
		return nil, err
	}
	s.deleteOwnAvatar(ctx, p.UserID, old)
	return s.Get(ctx, p)
}

func (s *ProfileService) RemoveAvatar(ctx context.Context, p *middleware.Principal) (*Profile, error) {
	var old *string
	err := s.db.QueryRow(ctx, `UPDATE users u SET avatar_url = NULL, updated_at = now()
		FROM (SELECT avatar_url FROM users WHERE id = $1) prev WHERE u.id = $1 RETURNING prev.avatar_url`, p.UserID).Scan(&old)
	if err != nil {
		return nil, err
	}
	s.deleteOwnAvatar(ctx, p.UserID, old)
	return s.Get(ctx, p)
}

// deleteOwnAvatar removes a previously uploaded file (not Google/Apple photo URLs).
func (s *ProfileService) deleteOwnAvatar(ctx context.Context, userID string, url *string) {
	if url == nil {
		return
	}
	prefix := s.store.PublicURL("")
	if !strings.HasPrefix(*url, prefix+"avatars/"+userID+"/") {
		return
	}
	if err := s.store.Delete(ctx, storage.Public, strings.TrimPrefix(*url, prefix)); err != nil {
		slog.WarnContext(ctx, "old avatar not deleted", "error", err)
	}
}

func (s *ProfileService) checkPassword(ctx context.Context, q database.DBTX, userID string, given *string, field string) (hasPassword bool, err error) {
	var hash string
	err = q.QueryRow(ctx, `SELECT password_hash FROM user_credentials WHERE user_id = $1`, userID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if given == nil || *given == "" {
		return true, apperror.Validation(map[string][]string{field: {"This field is required"}})
	}
	ok, err := security.VerifyPassword(*given, hash)
	if err != nil {
		return true, err
	}
	if !ok {
		return true, apperror.Validation(map[string][]string{field: {"Password is incorrect"}})
	}
	return true, nil
}

// ChangePassword updates (or, for social-only accounts, sets) the password and
// signs out every other device (PRD §24.1).
func (s *ProfileService) ChangePassword(ctx context.Context, p *middleware.Principal, req ChangePasswordRequest) error {
	if problems := security.ValidatePasswordStrength(req.NewPassword); len(problems) > 0 {
		return apperror.Validation(map[string][]string{"new_password": problems})
	}
	if req.CurrentPassword != "" && req.CurrentPassword == req.NewPassword {
		return apperror.Validation(map[string][]string{"new_password": {"Must be different from the current password"}})
	}
	hash, err := security.HashPassword(req.NewPassword)
	if err != nil {
		return err
	}
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := s.checkPassword(ctx, tx, p.UserID, &req.CurrentPassword, "current_password"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO user_credentials (user_id, password_hash) VALUES ($1, $2)
			ON CONFLICT (user_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, password_changed_at = now()`,
			p.UserID, hash); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now(), revoked_reason = 'password_changed'
			WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL`, p.UserID, p.SessionID)
		return err
	})
}

// RequestDeletion marks the account for deletion and signs it out everywhere
// (PRD §6.2). Personal data is removed later by the retention process; open
// bookings must be finished or cancelled first.
func (s *ProfileService) RequestDeletion(ctx context.Context, p *middleware.Principal, req DeleteAccountRequest) error {
	if p.Role == middleware.RoleAdmin {
		return apperror.Forbidden("Administrator accounts cannot be deleted from the app")
	}
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := s.checkPassword(ctx, tx, p.UserID, req.Password, "password"); err != nil {
			return err
		}
		var open int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM bookings WHERE (customer_id = $1 OR provider_id = $1)
			AND status IN ('pending', 'accepted', 'awaiting_payment', 'confirmed', 'active')`, p.UserID).Scan(&open); err != nil {
			return err
		}
		if open > 0 {
			return apperror.Conflict("You have open bookings. Complete or cancel them before deleting your account.").WithCode("OPEN_BOOKINGS")
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET status = 'deletion_requested', updated_at = now() WHERE id = $1`, p.UserID); err != nil {
			return err
		}
		reason := "deletion_requested"
		if req.Reason != nil && strings.TrimSpace(*req.Reason) != "" {
			slog.InfoContext(ctx, "account deletion requested", "user", p.UserID, "reason", strings.TrimSpace(*req.Reason))
		}
		if _, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = now(), revoked_reason = $2
			WHERE user_id = $1 AND revoked_at IS NULL`, p.UserID, reason); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM device_tokens WHERE user_id = $1`, p.UserID)
		return err
	})
}

// ---------------------------------------------------------------- HTTP

type ProfileHandler struct{ svc *ProfileService }

func NewProfileHandler(svc *ProfileService) *ProfileHandler { return &ProfileHandler{svc: svc} }

// RegisterRoutes mounts PRD §21.2 (sessions are in the auth module).
func (h *ProfileHandler) RegisterRoutes(signedIn *gin.RouterGroup) {
	signedIn.GET("/users/me", h.get)
	signedIn.PATCH("/users/me", h.update)
	signedIn.POST("/users/me/avatar", middleware.BodyLimit(MaxAvatarUploadBytes), h.uploadAvatar)
	signedIn.DELETE("/users/me/avatar", h.removeAvatar)
	signedIn.PATCH("/users/me/password", h.changePassword)
	signedIn.DELETE("/users/me", h.requestDeletion)
}

func (h *ProfileHandler) get(c *gin.Context) {
	pr, err := h.svc.Get(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Profile", pr)
}

func (h *ProfileHandler) update(c *gin.Context) {
	var req UpdateProfileRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	pr, err := h.svc.Update(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Profile updated", pr)
}

func (h *ProfileHandler) uploadAvatar(c *gin.Context) {
	fh, err := c.FormFile("avatar")
	if err != nil {
		fh = nil
	}
	pr, err := h.svc.UploadAvatar(c.Request.Context(), middleware.CurrentPrincipal(c), fh)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Profile image updated", pr)
}

func (h *ProfileHandler) removeAvatar(c *gin.Context) {
	pr, err := h.svc.RemoveAvatar(c.Request.Context(), middleware.CurrentPrincipal(c))
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Profile image removed", pr)
}

func (h *ProfileHandler) changePassword(c *gin.Context) {
	var req ChangePasswordRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	if err := h.svc.ChangePassword(c.Request.Context(), middleware.CurrentPrincipal(c), req); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Password changed. Other devices have been signed out.", nil)
}

func (h *ProfileHandler) requestDeletion(c *gin.Context) {
	var req DeleteAccountRequest
	if c.Request.ContentLength != 0 {
		if err := validator.BindJSON(c, &req); err != nil {
			response.Error(c, err)
			return
		}
	}
	if err := h.svc.RequestDeletion(c.Request.Context(), middleware.CurrentPrincipal(c), req); err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Account deletion requested. You have been signed out.", nil)
}
