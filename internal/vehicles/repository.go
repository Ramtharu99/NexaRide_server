package vehicles

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/database"
	"nexaride-backend/pkg/pagination"
)

var errNotFound = apperror.NotFound("Vehicle not found")

func isUnique(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && (constraint == "" || pg.ConstraintName == constraint)
}

// selectVehicle joins everything a vehicle response needs. Aliases match
// availability.PublishedSQL (v, pp, pu). %s is the distance expression.
const selectVehicle = `
	SELECT v.id, v.provider_id, pp.business_name, v.category_id, c.name, c.slug,
	       v.name, v.brand, v.model, v.manufacturing_year, v.registration_number,
	       v.fuel_type, v.transmission, v.seating_capacity, v.price_per_day,
	       v.description, v.location, v.city, v.latitude, v.longitude,
	       v.available_from, v.available_until, v.status, v.status_reason,
	       v.rating_avg, v.rating_count, v.booking_count, v.submitted_at, v.approved_at,
	       v.created_at, v.updated_at, img.storage_key, %s AS distance_km
	FROM vehicles v
	JOIN provider_profiles pp ON pp.user_id = v.provider_id
	JOIN users pu ON pu.id = v.provider_id
	JOIN vehicle_categories c ON c.id = v.category_id
	LEFT JOIN LATERAL (
		SELECT storage_key FROM vehicle_images i WHERE i.vehicle_id = v.id
		ORDER BY i.is_primary DESC, i.sort_order, i.created_at LIMIT 1
	) img ON true`

const fromVehicle = `
	FROM vehicles v
	JOIN provider_profiles pp ON pp.user_id = v.provider_id
	JOIN users pu ON pu.id = v.provider_id
	JOIN vehicle_categories c ON c.id = v.category_id`

func scanVehicle(row pgx.Row) (*Vehicle, error) {
	var v Vehicle
	err := row.Scan(&v.ID, &v.ProviderID, &v.ProviderName, &v.CategoryID, &v.CategoryName, &v.CategorySlug,
		&v.Name, &v.Brand, &v.Model, &v.ManufacturingYear, &v.RegistrationNumber,
		&v.FuelType, &v.Transmission, &v.SeatingCapacity, &v.PricePerDay,
		&v.Description, &v.Location, &v.City, &v.Latitude, &v.Longitude,
		&v.AvailableFrom, &v.AvailableUntil, &v.Status, &v.StatusReason,
		&v.RatingAvg, &v.RatingCount, &v.BookingCount, &v.SubmittedAt, &v.ApprovedAt,
		&v.CreatedAt, &v.UpdatedAt, &v.MainImageKey, &v.DistanceKm)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNotFound
	}
	return &v, err
}

// getVehicle loads a non-deleted vehicle; lock takes a row lock for state changes.
func getVehicle(ctx context.Context, q database.DBTX, id string, lock bool) (*Vehicle, error) {
	sql := fmt.Sprintf(selectVehicle, "NULL::float8") + ` WHERE v.id = $1 AND v.deleted_at IS NULL`
	if lock {
		sql += ` FOR UPDATE OF v`
	}
	return scanVehicle(q.QueryRow(ctx, sql, id))
}

// ---- dynamic queries ----

type query struct {
	where []string
	args  []any
}

// arg appends a bind parameter and returns its placeholder.
func (q *query) arg(v any) string {
	q.args = append(q.args, v)
	return "$" + strconv.Itoa(len(q.args))
}

func (q *query) and(cond string) { q.where = append(q.where, cond) }

func (q *query) whereSQL() string {
	if len(q.where) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(q.where, " AND ")
}

// list runs a filtered, paginated vehicle query and returns rows plus total count.
func list(ctx context.Context, db database.DBTX, q *query, distance, orderBy string, p pagination.Params) ([]Vehicle, int, error) {
	var total int
	if err := db.QueryRow(ctx, `SELECT count(*) `+fromVehicle+q.whereSQL(), q.args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	sql := fmt.Sprintf(selectVehicle, distance) + q.whereSQL() + ` ORDER BY ` + orderBy +
		` LIMIT ` + q.arg(p.Limit()) + ` OFFSET ` + q.arg(p.Offset())
	rows, err := db.Query(ctx, sql, q.args...)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Vehicle, error) {
		v, err := scanVehicle(r)
		if err != nil {
			return Vehicle{}, err
		}
		return *v, nil
	})
	return items, total, err
}

type searchFilter struct {
	SearchQuery
	pickup, ret *time.Time
}

var sortOrders = map[string]string{
	"newest":     "v.created_at DESC, v.id",
	"price_asc":  "v.price_per_day ASC, v.id",
	"price_desc": "v.price_per_day DESC, v.id",
	"rating":     "v.rating_avg DESC, v.rating_count DESC, v.id",
	"popular":    "v.booking_count DESC, v.rating_count DESC, v.id",
	"distance":   "distance_km ASC, v.id",
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// searchVehicles applies PRD §9 filters to published listings only.
func searchVehicles(ctx context.Context, db database.DBTX, f searchFilter) ([]Vehicle, int, error) {
	q := &query{}
	q.and(availability.PublishedSQL)

	if f.Q != "" {
		q.and(`(v.name || ' ' || v.brand || ' ' || v.model) ILIKE ` + q.arg("%"+likeEscape(f.Q)+"%"))
	}
	if f.Category != "" {
		p := q.arg(f.Category)
		q.and(`(c.id::text = ` + p + ` OR c.slug = ` + p + `)`)
	}
	if f.City != "" {
		q.and(`lower(v.city) = lower(` + q.arg(strings.TrimSpace(f.City)) + `)`)
	}
	if f.MinPrice != nil {
		q.and(`v.price_per_day >= ` + q.arg(*f.MinPrice))
	}
	if f.MaxPrice != nil {
		q.and(`v.price_per_day <= ` + q.arg(*f.MaxPrice))
	}
	if f.FuelType != "" {
		q.and(`v.fuel_type = ` + q.arg(f.FuelType))
	}
	if f.Transmission != "" {
		q.and(`v.transmission = ` + q.arg(f.Transmission))
	}
	if f.Seats != nil {
		q.and(`v.seating_capacity >= ` + q.arg(*f.Seats))
	}
	if f.MinRating != nil {
		q.and(`v.rating_avg >= ` + q.arg(*f.MinRating))
	}
	if f.pickup != nil && f.ret != nil {
		q.and(availability.FreeSQL(q.arg(*f.pickup), q.arg(*f.ret)))
	}

	distance := "NULL::float8"
	if f.Lat != nil && f.Lng != nil {
		lat, lng := q.arg(*f.Lat), q.arg(*f.Lng)
		distance = fmt.Sprintf(`(6371 * acos(LEAST(1, GREATEST(-1,
			cos(radians(%[1]s::float8)) * cos(radians(v.latitude)) * cos(radians(v.longitude) - radians(%[2]s::float8))
			+ sin(radians(%[1]s::float8)) * sin(radians(v.latitude))))))`, lat, lng)
		// Bounding box first so the geo index narrows candidates, then exact radius.
		dLat := f.RadiusKm / 111.0
		dLng := f.RadiusKm / (111.0 * math.Max(math.Cos(*f.Lat*math.Pi/180), 0.01))
		q.and(`v.latitude BETWEEN ` + q.arg(*f.Lat-dLat) + ` AND ` + q.arg(*f.Lat+dLat))
		q.and(`v.longitude BETWEEN ` + q.arg(*f.Lng-dLng) + ` AND ` + q.arg(*f.Lng+dLng))
		q.and(distance + ` <= ` + q.arg(f.RadiusKm))
	}

	return list(ctx, db, q, distance, sortOrders[f.Sort], f.Params)
}

// ---- writes ----

func insertVehicle(ctx context.Context, tx database.DBTX, providerID string, r CreateRequest) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `
		INSERT INTO vehicles (provider_id, category_id, name, brand, model, manufacturing_year, registration_number,
			fuel_type, transmission, seating_capacity, price_per_day, description, location, city, latitude, longitude)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)
		RETURNING id`,
		providerID, r.CategoryID, r.Name, r.Brand, r.Model, r.ManufacturingYear, r.RegistrationNumber,
		r.FuelType, r.Transmission, r.SeatingCapacity, r.PricePerDay, r.Description, r.Location, r.City,
		*r.Latitude, *r.Longitude).Scan(&id)
	return id, err
}

func updateVehicle(ctx context.Context, tx database.DBTX, v *Vehicle) error {
	_, err := tx.Exec(ctx, `
		UPDATE vehicles SET category_id = $2, name = $3, brand = $4, model = $5, manufacturing_year = $6,
			registration_number = $7, fuel_type = $8, transmission = $9, seating_capacity = $10,
			price_per_day = $11, description = $12, location = $13, city = $14, latitude = $15, longitude = $16,
			updated_at = now()
		WHERE id = $1`,
		v.ID, v.CategoryID, v.Name, v.Brand, v.Model, v.ManufacturingYear, v.RegistrationNumber,
		v.FuelType, v.Transmission, v.SeatingCapacity, v.PricePerDay, v.Description, v.Location, v.City,
		v.Latitude, v.Longitude)
	return err
}

// setStatus changes a vehicle's status and records the change (PRD §8.4).
func setStatus(ctx context.Context, tx database.DBTX, v *Vehicle, to string, reason *string, actorID, actorRole string) error {
	_, err := tx.Exec(ctx, `
		UPDATE vehicles SET status = $2, status_reason = $3, updated_at = now(),
			submitted_at = CASE WHEN $2 = 'pending_approval' THEN now() ELSE submitted_at END,
			approved_at  = CASE WHEN $2 = 'approved' AND approved_at IS NULL THEN now() ELSE approved_at END
		WHERE id = $1`, v.ID, to, reason)
	if err != nil {
		return err
	}
	return recordHistory(ctx, tx, v.ID, &v.Status, to, reason, actorID, actorRole)
}

func recordHistory(ctx context.Context, tx database.DBTX, vehicleID string, from *string, to string, reason *string, actorID, actorRole string) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO vehicle_status_history (vehicle_id, from_status, to_status, reason, actor_id, actor_role)
		VALUES ($1, $2, $3, $4, $5, $6)`, vehicleID, from, to, reason, actorID, actorRole)
	return err
}

func listHistory(ctx context.Context, db database.DBTX, vehicleID string) ([]StatusChange, error) {
	rows, err := db.Query(ctx, `
		SELECT from_status, to_status, reason, actor_role, created_at FROM vehicle_status_history
		WHERE vehicle_id = $1 ORDER BY created_at DESC`, vehicleID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (StatusChange, error) {
		var s StatusChange
		err := r.Scan(&s.FromStatus, &s.ToStatus, &s.Reason, &s.ActorRole, &s.CreatedAt)
		return s, err
	})
}

// ---- images ----

func listImages(ctx context.Context, db database.DBTX, vehicleID string) ([]Image, error) {
	rows, err := db.Query(ctx, `
		SELECT id, vehicle_id, storage_key, content_type, size_bytes, is_primary, sort_order, created_at
		FROM vehicle_images WHERE vehicle_id = $1 ORDER BY is_primary DESC, sort_order, created_at`, vehicleID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Image, error) {
		var i Image
		err := r.Scan(&i.ID, &i.VehicleID, &i.StorageKey, &i.ContentType, &i.SizeBytes, &i.IsPrimary, &i.SortOrder, &i.CreatedAt)
		return i, err
	})
}

func countRows(ctx context.Context, db database.DBTX, sql string, args ...any) (int, error) {
	var n int
	err := db.QueryRow(ctx, sql, args...).Scan(&n)
	return n, err
}

// ---- documents ----

const documentColumns = `id, vehicle_id, document_type, storage_key, original_filename, content_type, size_bytes, created_at`

func scanDocument(row pgx.Row) (Document, error) {
	var d Document
	err := row.Scan(&d.ID, &d.VehicleID, &d.DocumentType, &d.StorageKey, &d.OriginalFilename, &d.ContentType, &d.SizeBytes, &d.CreatedAt)
	return d, err
}

func listDocuments(ctx context.Context, db database.DBTX, vehicleID string) ([]Document, error) {
	rows, err := db.Query(ctx, `SELECT `+documentColumns+` FROM vehicle_documents WHERE vehicle_id = $1 ORDER BY created_at`, vehicleID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Document, error) { return scanDocument(r) })
}

func getDocument(ctx context.Context, db database.DBTX, vehicleID, docID string) (Document, error) {
	d, err := scanDocument(db.QueryRow(ctx, `SELECT `+documentColumns+` FROM vehicle_documents WHERE id = $1 AND vehicle_id = $2`, docID, vehicleID))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, apperror.NotFound("Document not found")
	}
	return d, err
}
