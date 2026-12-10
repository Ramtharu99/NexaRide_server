package availability

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
)

const PublishedSQL = `v.status = 'approved' AND v.deleted_at IS NULL
	AND pp.status = 'approved' AND pu.status = 'active' AND pu.deleted_at IS NULL`

func FreeSQL(start, end string) string {
	return fmt.Sprintf(`(
		NOT EXISTS (SELECT 1 FROM vehicle_blocked_dates bd
			WHERE bd.vehicle_id = v.id AND bd.start_at < %[2]s AND bd.end_at > %[1]s)
		AND NOT EXISTS (SELECT 1 FROM bookings bk
			WHERE bk.vehicle_id = v.id AND `+HoldingBookingSQL+`
			  AND bk.pickup_at < %[2]s AND bk.return_at > %[1]s)
		AND (v.available_from IS NULL OR %[1]s >= (v.available_from::timestamp AT TIME ZONE 'Asia/Kathmandu'))
		AND (v.available_until IS NULL OR %[2]s <= ((v.available_until + 1)::timestamp AT TIME ZONE 'Asia/Kathmandu'))
	)`, start, end)
}

// HoldingBookingSQL is true for a booking (alias bk) that makes its vehicle unavailable.
const HoldingBookingSQL = `(bk.status IN ('accepted', 'confirmed', 'active')
	OR (bk.status = 'awaiting_payment' AND bk.payment_due_at > now()))`

const (
	maxPeriod       = 366 * 24 * time.Hour
	defaultCalendar = 90 * 24 * time.Hour
)

var errVehicleNotFound = apperror.NotFound("Vehicle not found")

type Period struct {
	ID      *string   `json:"id,omitempty"` // only shown to the owner / admin
	Type    string    `json:"type"`         // "blocked" or "booked"
	StartAt time.Time `json:"start_at"`
	EndAt   time.Time `json:"end_at"`
	Reason  *string   `json:"reason,omitempty"`
}

type CheckQuery struct {
	StartAt string `form:"start_at" json:"start_at"`
	EndAt   string `form:"end_at" json:"end_at"`
}

type CheckResponse struct {
	VehicleID          string    `json:"vehicle_id"`
	StartAt            time.Time `json:"start_at"`
	EndAt              time.Time `json:"end_at"`
	Available          *bool     `json:"available,omitempty"` // set when the caller asked about a specific period
	Reasons            []string  `json:"reasons,omitempty"`
	AvailableFrom      *string   `json:"available_from"`
	AvailableUntil     *string   `json:"available_until"`
	UnavailablePeriods []Period  `json:"unavailable_periods"`
}

type WindowRequest struct {
	AvailableFrom  *string `json:"available_from"` // YYYY-MM-DD or null (no limit)
	AvailableUntil *string `json:"available_until"`
}

type WindowResponse struct {
	VehicleID      string  `json:"vehicle_id"`
	AvailableFrom  *string `json:"available_from"`
	AvailableUntil *string `json:"available_until"`
}

type BlockRequest struct {
	StartAt string  `json:"start_at" binding:"required"`
	EndAt   string  `json:"end_at" binding:"required"`
	Reason  *string `json:"reason" binding:"omitempty,max=255"`
}

type VehicleCalendar struct {
	VehicleID      string   `json:"vehicle_id"`
	VehicleName    string   `json:"vehicle_name"`
	Status         string   `json:"status"`
	AvailableFrom  *string  `json:"available_from"`
	AvailableUntil *string  `json:"available_until"`
	BlockedPeriods []Period `json:"blocked_periods"`
}

type Service struct {
	db  *pgxpool.Pool
	now func() time.Time
}

func NewService(db *pgxpool.Pool) *Service { return &Service{db: db, now: time.Now} }

type vehicleAccess struct {
	ProviderID     string
	Status         string
	Published      bool
	AvailableFrom  *time.Time
	AvailableUntil *time.Time
}

func (s *Service) access(ctx context.Context, vehicleID string) (*vehicleAccess, error) {
	var a vehicleAccess
	err := s.db.QueryRow(ctx, `
		SELECT v.provider_id, v.status, (`+PublishedSQL+`), v.available_from, v.available_until
		FROM vehicles v
		JOIN provider_profiles pp ON pp.user_id = v.provider_id
		JOIN users pu ON pu.id = v.provider_id
		WHERE v.id = $1 AND v.deleted_at IS NULL`, vehicleID).
		Scan(&a.ProviderID, &a.Status, &a.Published, &a.AvailableFrom, &a.AvailableUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errVehicleNotFound
	}
	return &a, err
}

func canManage(p *middleware.Principal, a *vehicleAccess) bool {
	return p != nil && (p.Role == middleware.RoleAdmin || p.UserID == a.ProviderID)
}

// manageable loads a vehicle the caller may manage; others get 404 so IDs of
// other providers' vehicles are not confirmed (PRD §5.7 ownership).
func (s *Service) manageable(ctx context.Context, p *middleware.Principal, vehicleID string) (*vehicleAccess, error) {
	a, err := s.access(ctx, vehicleID)
	if err != nil {
		return nil, err
	}
	if !canManage(p, a) {
		return nil, errVehicleNotFound
	}
	return a, nil
}

// Check returns unavailable periods and, when start/end are given, whether the
// vehicle can be rented for that period (PRD §10.1 customers).
func (s *Service) Check(ctx context.Context, p *middleware.Principal, vehicleID string, q CheckQuery) (*CheckResponse, error) {
	a, err := s.access(ctx, vehicleID)
	if err != nil {
		return nil, err
	}
	owner := canManage(p, a)
	if !a.Published && !owner {
		return nil, errVehicleNotFound
	}

	now := s.now()
	resp := &CheckResponse{
		VehicleID:      vehicleID,
		AvailableFrom:  FormatDate(a.AvailableFrom),
		AvailableUntil: FormatDate(a.AvailableUntil),
	}
	asking := q.StartAt != "" || q.EndAt != ""
	if asking {
		start, end, err := ParseRange(q.StartAt, q.EndAt)
		if err != nil {
			return nil, err
		}
		if start.Before(now.Add(-time.Minute)) {
			return nil, apperror.Validation(map[string][]string{"start_at": {"Pickup time cannot be in the past"}})
		}
		resp.StartAt, resp.EndAt = start, end
	} else {
		resp.StartAt, resp.EndAt = now, now.Add(defaultCalendar)
	}

	if resp.UnavailablePeriods, err = s.blocked(ctx, vehicleID, resp.StartAt, resp.EndAt, owner); err != nil {
		return nil, err
	}

	if asking {
		var free bool
		if err := s.db.QueryRow(ctx, `SELECT `+FreeSQL("$2", "$3")+` FROM vehicles v WHERE v.id = $1`,
			vehicleID, resp.StartAt, resp.EndAt).Scan(&free); err != nil {
			return nil, err
		}
		if !a.Published {
			free = false
			resp.Reasons = append(resp.Reasons, "Listing is not published (status: "+a.Status+")")
		}
		if a.AvailableFrom != nil && resp.StartAt.Before(nepalMidnight(*a.AvailableFrom)) {
			resp.Reasons = append(resp.Reasons, "Vehicle is only available from "+*resp.AvailableFrom)
		}
		if a.AvailableUntil != nil && resp.EndAt.After(nepalMidnight(*a.AvailableUntil).AddDate(0, 0, 1)) {
			resp.Reasons = append(resp.Reasons, "Vehicle is only available until "+*resp.AvailableUntil)
		}
		if len(resp.UnavailablePeriods) > 0 {
			resp.Reasons = append(resp.Reasons, "Vehicle is unavailable for part of the requested period")
		}
		resp.Available = &free
	}
	return resp, nil
}

func ParseRange(startS, endS string) (time.Time, time.Time, error) {
	fields := map[string][]string{}
	if startS == "" {
		fields["start_at"] = []string{"This field is required"}
	}
	if endS == "" {
		fields["end_at"] = []string{"This field is required"}
	}
	if len(fields) > 0 {
		return time.Time{}, time.Time{}, apperror.Validation(fields)
	}
	start, err := ParseStart(startS)
	if err != nil {
		fields["start_at"] = []string{err.Error()}
	}
	end, err := ParseEnd(endS)
	if err != nil {
		fields["end_at"] = []string{err.Error()}
	}
	if len(fields) > 0 {
		return time.Time{}, time.Time{}, apperror.Validation(fields)
	}
	if !end.After(start) {
		return time.Time{}, time.Time{}, apperror.Validation(map[string][]string{"end_at": {"Must be after start_at"}})
	}
	if end.Sub(start) > maxPeriod {
		return time.Time{}, time.Time{}, apperror.Validation(map[string][]string{"end_at": {"Period cannot exceed 366 days"}})
	}
	return start, end, nil
}

func (s *Service) blocked(ctx context.Context, vehicleID string, from, to time.Time, withDetails bool) ([]Period, error) {
	rows, err := s.db.Query(ctx, `
		SELECT id, start_at, end_at, reason FROM vehicle_blocked_dates
		WHERE vehicle_id = $1 AND start_at < $3 AND end_at > $2
		ORDER BY start_at`, vehicleID, from, to)
	if err != nil {
		return nil, err
	}
	periods, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Period, error) {
		var p Period
		var id string
		err := r.Scan(&id, &p.StartAt, &p.EndAt, &p.Reason)
		p.Type = "blocked"
		if withDetails {
			p.ID = &id
		} else {
			p.Reason = nil
		}
		return p, err
	})
	if err != nil {
		return nil, err
	}
	rows, err = s.db.Query(ctx, `
		SELECT bk.id, bk.pickup_at, bk.return_at FROM bookings bk
		WHERE bk.vehicle_id = $1 AND `+HoldingBookingSQL+` AND bk.pickup_at < $3 AND bk.return_at > $2
		ORDER BY bk.pickup_at`, vehicleID, from, to)
	if err != nil {
		return nil, err
	}
	booked, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Period, error) {
		var p Period
		var id string
		err := r.Scan(&id, &p.StartAt, &p.EndAt)
		p.Type = "booked"
		if withDetails {
			p.ID = &id // booking ID, for the owner's calendar
		}
		return p, err
	})
	periods = append(periods, booked...)
	slices.SortFunc(periods, func(a, b Period) int { return a.StartAt.Compare(b.StartAt) })
	if periods == nil {
		periods = []Period{}
	}
	return periods, err
}

// SetWindow sets the date range the provider offers the vehicle in (PRD §10.1 "set available dates").
func (s *Service) SetWindow(ctx context.Context, p *middleware.Principal, vehicleID string, req WindowRequest) (*WindowResponse, error) {
	if _, err := s.manageable(ctx, p, vehicleID); err != nil {
		return nil, err
	}
	fields := map[string][]string{}
	from, until := parseOptionalDate(req.AvailableFrom, "available_from", fields), parseOptionalDate(req.AvailableUntil, "available_until", fields)
	if len(fields) == 0 && from != nil && until != nil && until.Before(*from) {
		fields["available_until"] = []string{"Must be on or after available_from"}
	}
	if len(fields) > 0 {
		return nil, apperror.Validation(fields)
	}
	var resp WindowResponse
	var f, u *time.Time
	err := s.db.QueryRow(ctx, `
		UPDATE vehicles SET available_from = $2::date, available_until = $3::date, updated_at = now()
		WHERE id = $1 RETURNING id, available_from, available_until`, vehicleID, FormatDate(from), FormatDate(until)).
		Scan(&resp.VehicleID, &f, &u)
	resp.AvailableFrom, resp.AvailableUntil = FormatDate(f), FormatDate(u)
	return &resp, err
}

func parseOptionalDate(s *string, field string, fields map[string][]string) *time.Time {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	d, err := ParseDate(*s)
	if err != nil {
		fields[field] = []string{"Must be a date in YYYY-MM-DD format"}
		return nil
	}
	return &d
}

// Block marks a period unavailable (PRD §10.1 "block unavailable dates").
func (s *Service) Block(ctx context.Context, p *middleware.Principal, vehicleID string, req BlockRequest) (*Period, error) {
	if _, err := s.manageable(ctx, p, vehicleID); err != nil {
		return nil, err
	}
	start, end, err := ParseRange(req.StartAt, req.EndAt)
	if err != nil {
		return nil, err
	}
	if !end.After(s.now()) {
		return nil, apperror.Validation(map[string][]string{"end_at": {"Cannot block a period that has already ended"}})
	}
	var reason *string
	if req.Reason != nil && strings.TrimSpace(*req.Reason) != "" {
		r := strings.TrimSpace(*req.Reason)
		reason = &r
	}
	out := Period{Type: "blocked", Reason: reason}
	var id string
	err = s.db.QueryRow(ctx, `
		INSERT INTO vehicle_blocked_dates (vehicle_id, start_at, end_at, reason, created_by)
		VALUES ($1, $2, $3, $4, $5) RETURNING id, start_at, end_at`,
		vehicleID, start, end, reason, p.UserID).Scan(&id, &out.StartAt, &out.EndAt)
	out.ID = &id
	return &out, err
}

func (s *Service) Unblock(ctx context.Context, p *middleware.Principal, vehicleID, blockID string) error {
	if _, err := s.manageable(ctx, p, vehicleID); err != nil {
		return err
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM vehicle_blocked_dates WHERE id = $1 AND vehicle_id = $2`, blockID, vehicleID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return apperror.NotFound("Blocked period not found")
	}
	return nil
}

// ProviderCalendar lists every vehicle of the provider with its window and
// blocked periods in [start, end) (PRD §21.6 /providers/me/availability).
func (s *Service) ProviderCalendar(ctx context.Context, p *middleware.Principal, q CheckQuery) ([]VehicleCalendar, error) {
	start, end := s.now(), s.now().Add(defaultCalendar)
	if q.StartAt != "" || q.EndAt != "" {
		var err error
		if start, end, err = ParseRange(q.StartAt, q.EndAt); err != nil {
			return nil, err
		}
	}
	rows, err := s.db.Query(ctx, `
		SELECT v.id, v.name, v.status, v.available_from, v.available_until,
		       b.id, b.kind, b.start_at, b.end_at, b.reason
		FROM vehicles v
		LEFT JOIN (
			SELECT vehicle_id, id, 'blocked' AS kind, start_at, end_at, reason FROM vehicle_blocked_dates
			UNION ALL
			SELECT bk.vehicle_id, bk.id, 'booked', bk.pickup_at, bk.return_at, 'Booking ' || bk.code
			FROM bookings bk WHERE `+HoldingBookingSQL+`
		) b ON b.vehicle_id = v.id AND b.start_at < $3 AND b.end_at > $2
		WHERE v.provider_id = $1 AND v.deleted_at IS NULL
		ORDER BY v.created_at DESC, v.id, b.start_at`, p.UserID, start, end)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []VehicleCalendar{}
	for rows.Next() {
		var vc VehicleCalendar
		var from, until, bStart, bEnd *time.Time
		var bID, bKind, bReason *string
		if err := rows.Scan(&vc.VehicleID, &vc.VehicleName, &vc.Status, &from, &until, &bID, &bKind, &bStart, &bEnd, &bReason); err != nil {
			return nil, err
		}
		if n := len(out); n == 0 || out[n-1].VehicleID != vc.VehicleID {
			vc.AvailableFrom, vc.AvailableUntil = FormatDate(from), FormatDate(until)
			vc.BlockedPeriods = []Period{}
			out = append(out, vc)
		}
		if bID != nil {
			last := &out[len(out)-1]
			last.BlockedPeriods = append(last.BlockedPeriods, Period{ID: bID, Type: *bKind, StartAt: *bStart, EndAt: *bEnd, Reason: bReason})
		}
	}
	return out, rows.Err()
}
