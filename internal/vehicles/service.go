package vehicles

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"nexaride-backend/internal/availability"
	"nexaride-backend/internal/notifications"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/storage"
)

type Service struct {
	db    *pgxpool.Pool
	store storage.Storage
	now   func() time.Time
}

func NewService(db *pgxpool.Pool, store storage.Storage) *Service {
	return &Service{db: db, store: store, now: time.Now}
}

func isAdmin(p *middleware.Principal) bool { return p != nil && p.Role == middleware.RoleAdmin }

func canManage(p *middleware.Principal, v *Vehicle) bool {
	return p != nil && (isAdmin(p) || p.UserID == v.ProviderID)
}

// manageable loads a vehicle the caller owns (or any, for admins). Others get a
// 404 so other providers' vehicle IDs are not confirmed (PRD §5.7).
func (s *Service) manageable(ctx context.Context, q database.DBTX, p *middleware.Principal, id string, lock bool) (*Vehicle, error) {
	v, err := getVehicle(ctx, q, id, lock)
	if err != nil {
		return nil, err
	}
	if !canManage(p, v) {
		return nil, errNotFound
	}
	return v, nil
}

func (s *Service) providerStatus(ctx context.Context, q database.DBTX, userID string) (string, error) {
	var status string
	err := q.QueryRow(ctx, `SELECT status FROM provider_profiles WHERE user_id = $1`, userID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return status, err
}

func errProviderNotApproved(status string) error {
	if status == "" {
		return apperror.Forbidden("You need an approved provider profile to manage vehicles").WithCode("PROVIDER_NOT_APPROVED")
	}
	return apperror.Forbidden("Your provider account is " + status + "; only approved providers can publish vehicles").
		WithCode("PROVIDER_NOT_APPROVED")
}

// ---------------------------------------------------------------- validation

func normalizeRegistration(s string) string {
	return strings.ToUpper(strings.Join(strings.Fields(s), " "))
}

func (s *Service) validate(ctx context.Context, q database.DBTX, categoryID string, year int, lat, lng float64) error {
	fields := map[string][]string{}
	maxYear := s.now().Year() + 1
	if year < 1980 || year > maxYear {
		fields["manufacturing_year"] = []string{"Must be between 1980 and " + strconv.Itoa(maxYear)}
	}
	if lat < minLat || lat > maxLat || lng < minLng || lng > maxLng {
		fields["latitude"] = []string{"Location must be within Nepal"}
	}
	var active bool
	err := q.QueryRow(ctx, `SELECT is_active FROM vehicle_categories WHERE id = $1`, categoryID).Scan(&active)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !active) {
		fields["category_id"] = []string{"Category not found"}
	} else if err != nil {
		return err
	}
	if len(fields) > 0 {
		return apperror.Validation(fields)
	}
	return nil
}

var errRegistrationTaken = apperror.Conflict("A vehicle with this registration number is already listed")

// ---------------------------------------------------------------- create / read

func (s *Service) Create(ctx context.Context, p *middleware.Principal, req CreateRequest) (*VehicleResponse, error) {
	req.RegistrationNumber = normalizeRegistration(req.RegistrationNumber)
	req.Name, req.Brand, req.Model = strings.TrimSpace(req.Name), strings.TrimSpace(req.Brand), strings.TrimSpace(req.Model)
	req.Location, req.City, req.Description = strings.TrimSpace(req.Location), strings.TrimSpace(req.City), strings.TrimSpace(req.Description)

	// Owner of the new listing: the caller, or (admins only, PRD §5.7) a chosen provider.
	ownerID := p.UserID
	if req.ProviderID != nil {
		if !isAdmin(p) {
			return nil, apperror.Forbidden("Only administrators can create vehicles for another provider")
		}
		ownerID = *req.ProviderID
	}

	var v *Vehicle
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		status, err := s.providerStatus(ctx, tx, ownerID)
		if err != nil {
			return err
		}
		if status != "approved" {
			if ownerID != p.UserID {
				return apperror.Validation(map[string][]string{"provider_id": {"Provider not found or not approved"}})
			}
			return errProviderNotApproved(status)
		}
		if err := s.validate(ctx, tx, req.CategoryID, req.ManufacturingYear, *req.Latitude, *req.Longitude); err != nil {
			return err
		}
		id, err := insertVehicle(ctx, tx, ownerID, req)
		if isUnique(err, "vehicles_registration_number_key") {
			return errRegistrationTaken
		}
		if err != nil {
			return err
		}
		if err := recordHistory(ctx, tx, id, nil, StatusDraft, nil, p.UserID, p.Role); err != nil {
			return err
		}
		v, err = getVehicle(ctx, tx, id, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	resp := toResponse(v, s.store, true)
	return &resp, nil
}

// Get returns a published vehicle to anyone, or any of the caller's own
// vehicles (all vehicles for admins) with private fields.
func (s *Service) Get(ctx context.Context, p *middleware.Principal, id string) (*VehicleResponse, error) {
	v, err := getVehicle(ctx, s.db, id, false)
	if err != nil {
		return nil, err
	}
	owner := canManage(p, v)
	if !owner {
		published, err := s.isPublished(ctx, id)
		if err != nil {
			return nil, err
		}
		if !published {
			return nil, errNotFound
		}
	}
	images, err := listImages(ctx, s.db, id)
	if err != nil {
		return nil, err
	}
	resp := toResponse(v, s.store, owner)
	resp.Images = toImageResponses(images, s.store)
	return &resp, nil
}

func (s *Service) isPublished(ctx context.Context, id string) (bool, error) {
	var ok bool
	err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 `+fromVehicle+` WHERE v.id = $1 AND `+availability.PublishedSQL+`)`, id).Scan(&ok)
	return ok, err
}

// ---------------------------------------------------------------- update / delete

func (s *Service) Update(ctx context.Context, p *middleware.Principal, id string, req UpdateRequest) (*VehicleResponse, error) {
	var out *Vehicle
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		v, err := s.manageable(ctx, tx, p, id, true)
		if err != nil {
			return err
		}
		if v.Status == StatusSuspended && !isAdmin(p) {
			return apperror.Forbidden("Suspended listings cannot be edited; contact support")
		}

		before := []any{v.CategoryID, v.Brand, v.Model, v.ManufacturingYear, v.RegistrationNumber}
		apply(v, req)
		if err := s.validate(ctx, tx, v.CategoryID, v.ManufacturingYear, v.Latitude, v.Longitude); err != nil {
			return err
		}
		err = updateVehicle(ctx, tx, v)
		if isUnique(err, "vehicles_registration_number_key") {
			return errRegistrationTaken
		}
		if err != nil {
			return err
		}

		// Changing what the vehicle *is* invalidates the admin's approval (PRD §8.4);
		// price, description, location and similar edits do not.
		after := []any{v.CategoryID, v.Brand, v.Model, v.ManufacturingYear, v.RegistrationNumber}
		if !slices.Equal(before, after) && (v.Status == StatusApproved || v.Status == StatusInactive) && !isAdmin(p) {
			reason := "Listing details changed; re-approval required"
			if err := setStatus(ctx, tx, v, StatusPendingApproval, &reason, p.UserID, p.Role); err != nil {
				return err
			}
		}
		out, err = getVehicle(ctx, tx, id, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	resp := toResponse(out, s.store, true)
	return &resp, nil
}

func apply(v *Vehicle, r UpdateRequest) {
	set := func(dst *string, src *string) {
		if src != nil {
			*dst = strings.TrimSpace(*src)
		}
	}
	set(&v.CategoryID, r.CategoryID)
	set(&v.Name, r.Name)
	set(&v.Brand, r.Brand)
	set(&v.Model, r.Model)
	set(&v.FuelType, r.FuelType)
	set(&v.Transmission, r.Transmission)
	set(&v.Description, r.Description)
	set(&v.Location, r.Location)
	set(&v.City, r.City)
	if r.RegistrationNumber != nil {
		v.RegistrationNumber = normalizeRegistration(*r.RegistrationNumber)
	}
	if r.ManufacturingYear != nil {
		v.ManufacturingYear = *r.ManufacturingYear
	}
	if r.SeatingCapacity != nil {
		v.SeatingCapacity = *r.SeatingCapacity
	}
	if r.PricePerDay != nil {
		v.PricePerDay = *r.PricePerDay
	}
	if r.Latitude != nil {
		v.Latitude = *r.Latitude
	}
	if r.Longitude != nil {
		v.Longitude = *r.Longitude
	}
}

// Delete soft-deletes a listing (PRD §8.3). The bookings module must add a
// check here that rejects deletion while upcoming or active bookings exist.
func (s *Service) Delete(ctx context.Context, p *middleware.Principal, id string) error {
	return database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		v, err := s.manageable(ctx, tx, p, id, true)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE vehicles SET deleted_at = now(), updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		return recordHistory(ctx, tx, id, &v.Status, "deleted", nil, p.UserID, p.Role)
	})
}

// ---------------------------------------------------------------- lifecycle

type transition struct {
	from   []string
	to     string
	reason *string
	check  func(ctx context.Context, tx pgx.Tx, v *Vehicle) error
}

func (s *Service) transition(ctx context.Context, p *middleware.Principal, id string, t transition, adminOnly bool) (*VehicleResponse, error) {
	var out *Vehicle
	err := database.WithTx(ctx, s.db, func(tx pgx.Tx) error {
		var v *Vehicle
		var err error
		if adminOnly {
			v, err = getVehicle(ctx, tx, id, true)
		} else {
			v, err = s.manageable(ctx, tx, p, id, true)
		}
		if err != nil {
			return err
		}
		if !slices.Contains(t.from, v.Status) {
			return apperror.Conflict("Cannot change listing from " + v.Status + " to " + t.to).WithCode("INVALID_STATUS_TRANSITION")
		}
		if t.check != nil {
			if err := t.check(ctx, tx, v); err != nil {
				return err
			}
		}
		if err := setStatus(ctx, tx, v, t.to, t.reason, p.UserID, p.Role); err != nil {
			return err
		}
		if err := notifyTransition(ctx, tx, p, v, t); err != nil {
			return err
		}
		out, err = getVehicle(ctx, tx, id, false)
		return err
	})
	if err != nil {
		return nil, err
	}
	resp := toResponse(out, s.store, true)
	return &resp, nil
}

// notifyTransition tells the provider about moderation decisions and admins
// about listings waiting for review (PRD §14.1).
func notifyTransition(ctx context.Context, tx pgx.Tx, p *middleware.Principal, v *Vehicle, t transition) error {
	if t.to == StatusPendingApproval && p.UserID == v.ProviderID {
		return notifications.SendToAdmins(ctx, tx, notifications.Message{
			Type: notifications.TypeAdminVerifyPending, Title: "Listing awaiting approval",
			Body: v.Name + " (" + v.City + ") was submitted for approval.", EntityType: notifications.EntityVehicle, EntityID: v.ID,
		})
	}
	if p.UserID == v.ProviderID {
		return nil
	}
	var body string
	switch t.to {
	case StatusApproved:
		body = v.Name + " is approved and now visible to customers."
	case StatusRejected:
		body = v.Name + " was not approved."
	case StatusSuspended:
		body = v.Name + " was suspended and is hidden from customers."
	default:
		return nil
	}
	if t.reason != nil {
		body += " Reason: " + *t.reason
	}
	return notifications.Send(ctx, tx, notifications.Message{
		Type: notifications.TypeVehicleReviewed, Title: "Listing update", Body: body,
		EntityType: notifications.EntityVehicle, EntityID: v.ID,
	}, v.ProviderID)
}

func (s *Service) requireApprovedProvider(ctx context.Context, tx pgx.Tx, v *Vehicle) error {
	status, err := s.providerStatus(ctx, tx, v.ProviderID)
	if err != nil {
		return err
	}
	if status != "approved" {
		return errProviderNotApproved(status)
	}
	return nil
}

// Submit sends a draft or rejected listing for admin approval. A listing needs
// at least one image and a registration document first.
func (s *Service) Submit(ctx context.Context, p *middleware.Principal, id string) (*VehicleResponse, error) {
	return s.transition(ctx, p, id, transition{
		from: []string{StatusDraft, StatusRejected},
		to:   StatusPendingApproval,
		check: func(ctx context.Context, tx pgx.Tx, v *Vehicle) error {
			if err := s.requireApprovedProvider(ctx, tx, v); err != nil {
				return err
			}
			images, err := countRows(ctx, tx, `SELECT count(*) FROM vehicle_images WHERE vehicle_id = $1`, v.ID)
			if err != nil {
				return err
			}
			docs, err := countRows(ctx, tx, `SELECT count(*) FROM vehicle_documents WHERE vehicle_id = $1 AND document_type = 'registration'`, v.ID)
			if err != nil {
				return err
			}
			fields := map[string][]string{}
			if images == 0 {
				fields["images"] = []string{"Upload at least one vehicle image"}
			}
			if docs == 0 {
				fields["documents"] = []string{"Upload the vehicle registration document"}
			}
			if len(fields) > 0 {
				return &apperror.Error{Status: http.StatusUnprocessableEntity, Code: "LISTING_INCOMPLETE", Message: "Listing is not ready for review", Fields: fields}
			}
			return nil
		},
	}, false)
}

// Deactivate temporarily hides an approved listing.
func (s *Service) Deactivate(ctx context.Context, p *middleware.Principal, id string) (*VehicleResponse, error) {
	return s.transition(ctx, p, id, transition{from: []string{StatusApproved}, to: StatusInactive}, false)
}

// Reactivate republishes a listing the provider deactivated.
func (s *Service) Reactivate(ctx context.Context, p *middleware.Principal, id string) (*VehicleResponse, error) {
	return s.transition(ctx, p, id, transition{
		from: []string{StatusInactive}, to: StatusApproved, check: s.requireApprovedProvider,
	}, false)
}

func (s *Service) Approve(ctx context.Context, admin *middleware.Principal, id string) (*VehicleResponse, error) {
	return s.transition(ctx, admin, id, transition{from: []string{StatusPendingApproval}, to: StatusApproved}, true)
}

func (s *Service) Reject(ctx context.Context, admin *middleware.Principal, id, reason string) (*VehicleResponse, error) {
	return s.transition(ctx, admin, id, transition{from: []string{StatusPendingApproval}, to: StatusRejected, reason: &reason}, true)
}

func (s *Service) Suspend(ctx context.Context, admin *middleware.Principal, id, reason string) (*VehicleResponse, error) {
	return s.transition(ctx, admin, id, transition{
		from: []string{StatusApproved, StatusInactive, StatusPendingApproval}, to: StatusSuspended, reason: &reason,
	}, true)
}

func (s *Service) Unsuspend(ctx context.Context, admin *middleware.Principal, id string) (*VehicleResponse, error) {
	return s.transition(ctx, admin, id, transition{from: []string{StatusSuspended}, to: StatusApproved}, true)
}

func (s *Service) History(ctx context.Context, p *middleware.Principal, id string) ([]StatusChange, error) {
	if _, err := s.manageable(ctx, s.db, p, id, false); err != nil {
		return nil, err
	}
	return listHistory(ctx, s.db, id)
}

// ---------------------------------------------------------------- lists & search

// Search implements GET /vehicles (PRD §9): published listings only, filtered,
// sorted and paginated server-side.
func (s *Service) Search(ctx context.Context, q SearchQuery) (pagination.Page[VehicleResponse], error) {
	q.Normalize()
	f := searchFilter{SearchQuery: q}
	fields := map[string][]string{}

	if (q.Lat == nil) != (q.Lng == nil) {
		fields["lat"] = []string{"lat and lng must be sent together"}
	}
	if q.Lat != nil && f.RadiusKm == 0 {
		f.RadiusKm = 25
	}
	if q.Lat == nil && q.RadiusKm != 0 {
		fields["radius_km"] = []string{"Requires lat and lng"}
	}
	if q.Sort == "distance" && q.Lat == nil {
		fields["sort"] = []string{"Sorting by distance requires lat and lng"}
	}
	if f.Sort == "" {
		f.Sort = "newest"
	}
	if q.MinPrice != nil && q.MaxPrice != nil && *q.MinPrice > *q.MaxPrice {
		fields["max_price"] = []string{"Must be greater than or equal to min_price"}
	}
	if q.PickupAt != "" || q.ReturnAt != "" {
		start, end, err := availability.ParseRange(q.PickupAt, q.ReturnAt)
		if err != nil {
			ae, _ := apperror.As(err)
			for k, v := range ae.Fields { // report under the search parameter names
				name := map[string]string{"start_at": "pickup_at", "end_at": "return_at"}[k]
				fields[name] = v
			}
		} else if start.Before(s.now().Add(-time.Minute)) {
			fields["pickup_at"] = []string{"Pickup time cannot be in the past"}
		} else {
			f.pickup, f.ret = &start, &end
		}
	}
	if len(fields) > 0 {
		return pagination.Page[VehicleResponse]{}, apperror.Validation(fields)
	}

	items, total, err := searchVehicles(ctx, s.db, f)
	if err != nil {
		return pagination.Page[VehicleResponse]{}, err
	}
	return pagination.NewPage(s.responses(items, false), q.Params, total), nil
}

// ListMine lists the caller's own vehicles in any status (GET /providers/me/vehicles).
func (s *Service) ListMine(ctx context.Context, p *middleware.Principal, lq ListQuery) (pagination.Page[VehicleResponse], error) {
	lq.ProviderID = p.UserID
	return s.list(ctx, lq)
}

// AdminList lists all vehicles, optionally by status or provider.
func (s *Service) AdminList(ctx context.Context, lq ListQuery) (pagination.Page[VehicleResponse], error) {
	return s.list(ctx, lq)
}

func (s *Service) list(ctx context.Context, lq ListQuery) (pagination.Page[VehicleResponse], error) {
	lq.Normalize()
	q := &query{}
	q.and("v.deleted_at IS NULL")
	if lq.Status != "" {
		q.and("v.status = " + q.arg(lq.Status))
	}
	if lq.ProviderID != "" {
		q.and("v.provider_id = " + q.arg(lq.ProviderID))
	}
	order := "v.created_at DESC, v.id"
	if lq.Status == StatusPendingApproval {
		order = "v.submitted_at ASC NULLS LAST, v.id" // review queue: oldest first
	}
	items, total, err := list(ctx, s.db, q, "NULL::float8", order, lq.Params)
	if err != nil {
		return pagination.Page[VehicleResponse]{}, err
	}
	return pagination.NewPage(s.responses(items, true), lq.Params, total), nil
}

func (s *Service) responses(items []Vehicle, private bool) []VehicleResponse {
	out := make([]VehicleResponse, 0, len(items))
	for i := range items {
		out = append(out, toResponse(&items[i], s.store, private))
	}
	return out
}
