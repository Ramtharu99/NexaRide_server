// Package support implements customer support tickets with replies and
// private attachments (PRD §18).
package support

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/storage"
)

const (
	StatusOpen               = "open"
	StatusInProgress         = "in_progress"
	StatusWaitingForCustomer = "waiting_for_customer"
	StatusResolved           = "resolved"
	StatusClosed             = "closed"

	maxAttachments     = 3
	maxAttachmentBytes = 5 << 20
	// MaxUploadBytes bounds a whole request with attachments.
	MaxUploadBytes = maxAttachments*maxAttachmentBytes + (1 << 20)
)

var (
	errNotFound           = apperror.NotFound("Support ticket not found")
	errAttachmentNotFound = apperror.NotFound("Attachment not found")
)

type CreateRequest struct {
	Category  string  `json:"category" form:"category" binding:"required,oneof=booking payment vehicle account provider other"`
	Subject   string  `json:"subject" form:"subject" binding:"required,min=5,max=150"`
	Message   string  `json:"message" form:"message" binding:"required,min=10,max=5000"`
	BookingID *string `json:"booking_id" form:"booking_id" binding:"omitempty,uuid"`
}

type MessageRequest struct {
	Body string `json:"body" form:"body" binding:"required,min=1,max=5000"`
}

type StatusRequest struct {
	Status string `json:"status" binding:"required,oneof=open in_progress waiting_for_customer resolved closed"`
}

type Attachment struct {
	ID          string `json:"id"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	DownloadURL string `json:"download_url"` // authenticated API path
}

type Message struct {
	ID          string       `json:"id"`
	SenderID    string       `json:"sender_id"`
	SenderName  string       `json:"sender_name"`
	SenderRole  string       `json:"sender_role"` // customer / provider / support
	Body        string       `json:"body"`
	Attachments []Attachment `json:"attachments"`
	CreatedAt   time.Time    `json:"created_at"`
}

type Ticket struct {
	ID           string     `json:"id"`
	UserID       string     `json:"user_id"`
	UserName     string     `json:"user_name"`
	Category     string     `json:"category"`
	Subject      string     `json:"subject"`
	Status       string     `json:"status"`
	BookingID    *string    `json:"booking_id"`
	MessageCount int        `json:"message_count"`
	LastMessage  *string    `json:"last_message_preview"`
	Messages     []Message  `json:"messages,omitempty"`
	ClosedAt     *time.Time `json:"closed_at"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

type ListQuery struct {
	Status string `form:"status" json:"status" binding:"omitempty,oneof=open in_progress waiting_for_customer resolved closed"`
	pagination.Params
}

type AdminListQuery struct {
	ListQuery
	Category string `form:"category" json:"category" binding:"omitempty,oneof=booking payment vehicle account provider other"`
	Q        string `form:"q" json:"q" binding:"omitempty,max=100"` // subject, user name or email
}

type Service struct {
	db    *pgxpool.Pool
	store storage.Storage
}

func NewService(db *pgxpool.Pool, store storage.Storage) *Service {
	return &Service{db: db, store: store}
}

const selectTicket = `
	SELECT t.id, t.user_id, u.full_name, t.category, t.subject, t.status, t.booking_id::text,
	       (SELECT count(*) FROM support_messages m WHERE m.ticket_id = t.id),
	       (SELECT left(m.body, 120) FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC LIMIT 1),
	       t.closed_at, t.created_at, t.updated_at
	FROM support_tickets t JOIN users u ON u.id = t.user_id`

func scanTicket(r pgx.Row) (*Ticket, error) {
	var t Ticket
	err := r.Scan(&t.ID, &t.UserID, &t.UserName, &t.Category, &t.Subject, &t.Status, &t.BookingID,
		&t.MessageCount, &t.LastMessage, &t.ClosedAt, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &t, err
}

// ---------------------------------------------------------------- attachments

type stored struct {
	key, name, contentType string
	size                   int64
}

// saveFiles validates (by content sniffing) and stores attachments privately.
func (s *Service) saveFiles(ctx context.Context, ticketID string, files []*multipart.FileHeader) ([]stored, error) {
	if len(files) > maxAttachments {
		return nil, apperror.Validation(map[string][]string{"attachments": {fmt.Sprintf("At most %d files per message", maxAttachments)}})
	}
	var out []stored
	fail := func(err error) ([]stored, error) {
		s.removeFiles(ctx, out)
		return nil, err
	}
	for _, fh := range files {
		if fh.Size > maxAttachmentBytes {
			return fail(apperror.Validation(map[string][]string{"attachments": {fh.Filename + " is larger than 5 MB"}}))
		}
		f, err := fh.Open()
		if err != nil {
			return fail(err)
		}
		sniffed, err := storage.Sniff(f)
		if err != nil {
			f.Close()
			return fail(err)
		}
		kind, ok := storage.DocumentKind(sniffed) // PDF, JPEG, PNG
		if !ok {
			if kind, ok = storage.ImageKind(sniffed); !ok {
				f.Close()
				return fail(apperror.Validation(map[string][]string{"attachments": {fh.Filename + " has an unsupported type; allowed: PDF, JPEG, PNG, WebP"}}))
			}
		}
		key := storage.NewKey("support/"+ticketID, kind.Ext)
		err = s.store.Put(ctx, storage.Private, key, io.LimitReader(f, maxAttachmentBytes+1))
		f.Close()
		if err != nil {
			return fail(err)
		}
		out = append(out, stored{key: key, name: cleanFilename(fh.Filename), contentType: kind.ContentType, size: fh.Size})
	}
	return out, nil
}

func (s *Service) removeFiles(ctx context.Context, files []stored) {
	for _, f := range files {
		if err := s.store.Delete(ctx, storage.Private, f.key); err != nil {
			slog.WarnContext(ctx, "support attachment cleanup failed", "key", f.key, "error", err)
		}
	}
}

func cleanFilename(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '"' {
			return -1
		}
		return r
	}, name)
	if len(name) > 150 {
		name = name[len(name)-150:]
	}
	if name == "" || name == "." || name == "/" {
		name = "attachment"
	}
	return name
}

func senderRole(p *middleware.Principal) string {
	if p.Role == middleware.RoleAdmin {
		return "support"
	}
	return p.Role
}

func (s *Service) addMessage(ctx context.Context, tx pgx.Tx, ticketID string, p *middleware.Principal, body string, files []stored) error {
	var msgID string
	if err := tx.QueryRow(ctx, `INSERT INTO support_messages (ticket_id, sender_id, sender_role, body)
		VALUES ($1, $2, $3, $4) RETURNING id`, ticketID, p.UserID, senderRole(p), strings.TrimSpace(body)).Scan(&msgID); err != nil {
		return err
	}
	for _, f := range files {
		if _, err := tx.Exec(ctx, `INSERT INTO support_attachments (message_id, storage_key, original_filename, content_type, size_bytes)
			VALUES ($1, $2, $3, $4, $5)`, msgID, f.key, f.name, f.contentType, f.size); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------- customer side

func (s *Service) Create(ctx context.Context, p *middleware.Principal, req CreateRequest, files []*multipart.FileHeader) (*Ticket, error) {
	var ticketID string
	if err := s.db.QueryRow(ctx, `SELECT gen_random_uuid()::text`).Scan(&ticketID); err != nil {
		return nil, err
	}
	if req.BookingID != nil {
		var ok bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM bookings WHERE id = $1 AND (customer_id = $2 OR provider_id = $2))`,
			*req.BookingID, p.UserID).Scan(&ok); err != nil {
			return nil, err
		}
		if !ok {
			return nil, apperror.Validation(map[string][]string{"booking_id": {"Booking not found"}})
		}
	}
	saved, err := s.saveFiles(ctx, ticketID, files)
	if err != nil {
		return nil, err
	}
	err = database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO support_tickets (id, user_id, category, subject, booking_id)
			VALUES ($1, $2, $3, $4, $5)`, ticketID, p.UserID, req.Category, strings.TrimSpace(req.Subject), req.BookingID); err != nil {
			return err
		}
		if err := s.addMessage(ctx, tx, ticketID, p, req.Message, saved); err != nil {
			return err
		}
		return notifications.SendToAdmins(ctx, tx, notifications.Message{
			Type: notifications.TypeSupportReply, Title: "New support ticket",
			Body: "[" + req.Category + "] " + strings.TrimSpace(req.Subject), EntityType: notifications.EntityTicket, EntityID: ticketID,
		})
	})
	if err != nil {
		s.removeFiles(ctx, saved)
		return nil, err
	}
	return s.Get(ctx, p, ticketID)
}

func (s *Service) access(ctx context.Context, p *middleware.Principal, id string) (*Ticket, error) {
	t, err := scanTicket(s.db.QueryRow(ctx, selectTicket+` WHERE t.id = $1`, id))
	if err != nil {
		return nil, err
	}
	if t.UserID != p.UserID && p.Role != middleware.RoleAdmin {
		return nil, errNotFound
	}
	return t, nil
}

// Get returns a ticket with its conversation to its owner or an admin.
func (s *Service) Get(ctx context.Context, p *middleware.Principal, id string) (*Ticket, error) {
	t, err := s.access(ctx, p, id)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(ctx, `
		SELECT m.id, m.sender_id, u.full_name, m.sender_role, m.body, m.created_at,
		       a.id, a.original_filename, a.content_type, a.size_bytes
		FROM support_messages m
		JOIN users u ON u.id = m.sender_id
		LEFT JOIN support_attachments a ON a.message_id = m.id
		WHERE m.ticket_id = $1 ORDER BY m.created_at, m.id, a.created_at`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	t.Messages = []Message{}
	for rows.Next() {
		var m Message
		var aID, aName, aType *string
		var aSize *int64
		if err := rows.Scan(&m.ID, &m.SenderID, &m.SenderName, &m.SenderRole, &m.Body, &m.CreatedAt, &aID, &aName, &aType, &aSize); err != nil {
			return nil, err
		}
		if n := len(t.Messages); n == 0 || t.Messages[n-1].ID != m.ID {
			m.Attachments = []Attachment{}
			t.Messages = append(t.Messages, m)
		}
		if aID != nil {
			last := &t.Messages[len(t.Messages)-1]
			last.Attachments = append(last.Attachments, Attachment{ID: *aID, Filename: *aName, ContentType: *aType, SizeBytes: *aSize,
				DownloadURL: "/api/v1/support/tickets/" + id + "/attachments/" + *aID})
		}
	}
	return t, rows.Err()
}

func (s *Service) list(ctx context.Context, where string, args []any, pp pagination.Params) (pagination.Page[Ticket], error) {
	pp.Normalize()
	var total int
	if err := s.db.QueryRow(ctx, `SELECT count(*) FROM support_tickets t JOIN users u ON u.id = t.user_id `+where, args...).Scan(&total); err != nil {
		return pagination.Page[Ticket]{}, err
	}
	n := len(args)
	rows, err := s.db.Query(ctx, selectTicket+" "+where+fmt.Sprintf(" ORDER BY t.updated_at DESC LIMIT $%d OFFSET $%d", n+1, n+2),
		append(args, pp.Limit(), pp.Offset())...)
	if err != nil {
		return pagination.Page[Ticket]{}, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Ticket, error) {
		t, err := scanTicket(r)
		if err != nil {
			return Ticket{}, err
		}
		return *t, nil
	})
	return pagination.NewPage(items, pp, total), err
}

func (s *Service) ListMine(ctx context.Context, p *middleware.Principal, q ListQuery) (pagination.Page[Ticket], error) {
	return s.list(ctx, `WHERE t.user_id = $1 AND ($2 = '' OR t.status = $2)`, []any{p.UserID, q.Status}, q.Params)
}

func (s *Service) AdminList(ctx context.Context, q AdminListQuery) (pagination.Page[Ticket], error) {
	term := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(q.Q))
	return s.list(ctx, `WHERE ($1 = '' OR t.status = $1) AND ($2 = '' OR t.category = $2)
		AND ($3 = '' OR t.subject ILIKE '%' || $3 || '%' OR u.full_name ILIKE '%' || $3 || '%' OR u.email ILIKE '%' || $3 || '%')`,
		[]any{q.Status, q.Category, term}, q.Params)
}

// Reply adds a message. A customer reply reopens a ticket that was waiting on
// them or resolved; a support reply moves it to waiting_for_customer and
// notifies the customer.
func (s *Service) Reply(ctx context.Context, p *middleware.Principal, id string, req MessageRequest, files []*multipart.FileHeader) (*Ticket, error) {
	t, err := s.access(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if t.Status == StatusClosed {
		return nil, apperror.Conflict("This ticket is closed. Please open a new ticket.")
	}
	saved, err := s.saveFiles(ctx, id, files)
	if err != nil {
		return nil, err
	}
	err = database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if err := s.addMessage(ctx, tx, id, p, req.Body, saved); err != nil {
			return err
		}
		next := t.Status
		if p.UserID == t.UserID {
			if t.Status == StatusWaitingForCustomer || t.Status == StatusResolved {
				next = StatusOpen
			}
		} else {
			next = StatusWaitingForCustomer
		}
		if _, err := tx.Exec(ctx, `UPDATE support_tickets SET status = $2, updated_at = now() WHERE id = $1`, id, next); err != nil {
			return err
		}
		if p.UserID == t.UserID {
			return notifications.SendToAdmins(ctx, tx, notifications.Message{
				Type: notifications.TypeSupportReply, Title: "Customer replied: " + t.Subject,
				Body: preview(req.Body), EntityType: notifications.EntityTicket, EntityID: id,
			})
		}
		return notifications.Send(ctx, tx, notifications.Message{
			Type: notifications.TypeSupportReply, Title: "Support replied: " + t.Subject,
			Body: preview(req.Body), EntityType: notifications.EntityTicket, EntityID: id,
		}, t.UserID)
	})
	if err != nil {
		s.removeFiles(ctx, saved)
		return nil, err
	}
	return s.Get(ctx, p, id)
}

func preview(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 120 {
		return string(r[:120]) + "…"
	}
	return s
}

// Close lets the owner close their ticket.
func (s *Service) Close(ctx context.Context, p *middleware.Principal, id string) (*Ticket, error) {
	t, err := s.access(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if t.UserID != p.UserID {
		return nil, errNotFound
	}
	return s.setStatus(ctx, p, t, StatusClosed)
}

// SetStatus is the admin's control over a ticket (PRD §18 "manage support tickets").
func (s *Service) SetStatus(ctx context.Context, p *middleware.Principal, id, status string) (*Ticket, error) {
	t, err := s.access(ctx, p, id)
	if err != nil {
		return nil, err
	}
	return s.setStatus(ctx, p, t, status)
}

func (s *Service) setStatus(ctx context.Context, p *middleware.Principal, t *Ticket, status string) (*Ticket, error) {
	if t.Status == status {
		return s.Get(ctx, p, t.ID)
	}
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE support_tickets SET status = $2, updated_at = now(),
			closed_at = CASE WHEN $2 = 'closed' THEN now() ELSE NULL END WHERE id = $1`, t.ID, status); err != nil {
			return err
		}
		if p.UserID != t.UserID && (status == StatusResolved || status == StatusClosed) {
			return notifications.Send(ctx, tx, notifications.Message{
				Type: notifications.TypeSupportReply, Title: "Ticket " + status,
				Body:       fmt.Sprintf("Your support ticket \"%s\" was marked %s.", t.Subject, status),
				EntityType: notifications.EntityTicket, EntityID: t.ID,
			}, t.UserID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.Get(ctx, p, t.ID)
}

// OpenAttachment streams a private attachment to the ticket owner or an admin.
func (s *Service) OpenAttachment(ctx context.Context, p *middleware.Principal, ticketID, attachmentID string) (*Attachment, io.ReadCloser, error) {
	if _, err := s.access(ctx, p, ticketID); err != nil {
		return nil, nil, err
	}
	var a Attachment
	var key string
	err := s.db.QueryRow(ctx, `SELECT a.id, a.original_filename, a.content_type, a.size_bytes, a.storage_key
		FROM support_attachments a JOIN support_messages m ON m.id = a.message_id
		WHERE a.id = $1 AND m.ticket_id = $2`, attachmentID, ticketID).Scan(&a.ID, &a.Filename, &a.ContentType, &a.SizeBytes, &key)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, errAttachmentNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	rc, err := s.store.Open(ctx, storage.Private, key)
	if errors.Is(err, storage.ErrNotFound) {
		return nil, nil, errAttachmentNotFound
	}
	return &a, rc, err
}
