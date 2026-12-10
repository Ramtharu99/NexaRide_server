package vehicles

import (
	"time"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/pagination"
	"nexaride-backend/pkg/storage"
)

// ---- requests ----

type CreateRequest struct {
	// Admins only: create the listing for this provider (user ID). When an admin
	// omits it, the listing belongs to the admin's own (platform) provider profile.
	ProviderID         *string  `json:"provider_id" binding:"omitempty,uuid"`
	CategoryID         string   `json:"category_id" binding:"required,uuid"`
	Name               string   `json:"name" binding:"required,min=2,max=120"`
	Brand              string   `json:"brand" binding:"required,min=1,max=60"`
	Model              string   `json:"model" binding:"required,min=1,max=60"`
	ManufacturingYear  int      `json:"manufacturing_year" binding:"required"`
	RegistrationNumber string   `json:"registration_number" binding:"required,min=3,max=30"`
	FuelType           string   `json:"fuel_type" binding:"required,oneof=petrol diesel electric hybrid"`
	Transmission       string   `json:"transmission" binding:"required,oneof=manual automatic"`
	SeatingCapacity    int      `json:"seating_capacity" binding:"required,min=1,max=60"`
	PricePerDay        int      `json:"price_per_day" binding:"required,min=100,max=1000000"`
	Description        string   `json:"description" binding:"max=5000"`
	Location           string   `json:"location" binding:"required,min=3,max=255"`
	City               string   `json:"city" binding:"required,min=2,max=100"`
	Latitude           *float64 `json:"latitude" binding:"required"`
	Longitude          *float64 `json:"longitude" binding:"required"`
}

// UpdateRequest is a partial update: only fields that are sent change.
type UpdateRequest struct {
	CategoryID         *string  `json:"category_id" binding:"omitempty,uuid"`
	Name               *string  `json:"name" binding:"omitempty,min=2,max=120"`
	Brand              *string  `json:"brand" binding:"omitempty,min=1,max=60"`
	Model              *string  `json:"model" binding:"omitempty,min=1,max=60"`
	ManufacturingYear  *int     `json:"manufacturing_year"`
	RegistrationNumber *string  `json:"registration_number" binding:"omitempty,min=3,max=30"`
	FuelType           *string  `json:"fuel_type" binding:"omitempty,oneof=petrol diesel electric hybrid"`
	Transmission       *string  `json:"transmission" binding:"omitempty,oneof=manual automatic"`
	SeatingCapacity    *int     `json:"seating_capacity" binding:"omitempty,min=1,max=60"`
	PricePerDay        *int     `json:"price_per_day" binding:"omitempty,min=100,max=1000000"`
	Description        *string  `json:"description" binding:"omitempty,max=5000"`
	Location           *string  `json:"location" binding:"omitempty,min=3,max=255"`
	City               *string  `json:"city" binding:"omitempty,min=2,max=100"`
	Latitude           *float64 `json:"latitude"`
	Longitude          *float64 `json:"longitude"`
}

// SearchQuery holds PRD §9.1 filters and §9.2 sorting for GET /vehicles.
type SearchQuery struct {
	Q            string   `form:"q" json:"q" binding:"omitempty,max=100"`
	Category     string   `form:"category" json:"category" binding:"omitempty,max=60"` // id or slug
	City         string   `form:"city" json:"city" binding:"omitempty,max=100"`
	Lat          *float64 `form:"lat" json:"lat" binding:"omitempty,gte=-90,lte=90"`
	Lng          *float64 `form:"lng" json:"lng" binding:"omitempty,gte=-180,lte=180"`
	RadiusKm     float64  `form:"radius_km" json:"radius_km" binding:"omitempty,gt=0,lte=300"`
	PickupAt     string   `form:"pickup_at" json:"pickup_at"`
	ReturnAt     string   `form:"return_at" json:"return_at"`
	MinPrice     *int     `form:"min_price" json:"min_price" binding:"omitempty,min=0"`
	MaxPrice     *int     `form:"max_price" json:"max_price" binding:"omitempty,min=0"`
	FuelType     string   `form:"fuel_type" json:"fuel_type" binding:"omitempty,oneof=petrol diesel electric hybrid"`
	Transmission string   `form:"transmission" json:"transmission" binding:"omitempty,oneof=manual automatic"`
	Seats        *int     `form:"seats" json:"seats" binding:"omitempty,min=1,max=60"` // minimum seats
	MinRating    *float64 `form:"min_rating" json:"min_rating" binding:"omitempty,gte=0,lte=5"`
	Sort         string   `form:"sort" json:"sort" binding:"omitempty,oneof=newest price_asc price_desc rating popular distance"`
	pagination.Params
}

type ListQuery struct {
	Status     string `form:"status" json:"status" binding:"omitempty,oneof=draft pending_approval approved rejected suspended inactive"`
	ProviderID string `form:"provider_id" json:"provider_id" binding:"omitempty,uuid"`
	pagination.Params
}

type ReasonRequest struct {
	Reason string `json:"reason" binding:"required,min=3,max=500"`
}

// ---- responses ----

type CategoryRef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

type ProviderRef struct {
	ID           string `json:"id"`
	BusinessName string `json:"business_name"`
}

type ImageResponse struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	IsPrimary bool   `json:"is_primary"`
	SortOrder int    `json:"sort_order"`
}

type DocumentResponse struct {
	ID               string    `json:"id"`
	DocumentType     string    `json:"document_type"`
	OriginalFilename string    `json:"original_filename"`
	ContentType      string    `json:"content_type"`
	SizeBytes        int64     `json:"size_bytes"`
	DownloadURL      string    `json:"download_url"` // authorized endpoint, never a public URL
	CreatedAt        time.Time `json:"created_at"`
}

type VehicleResponse struct {
	ID                string          `json:"id"`
	Name              string          `json:"name"`
	Brand             string          `json:"brand"`
	Model             string          `json:"model"`
	ManufacturingYear int             `json:"manufacturing_year"`
	Category          CategoryRef     `json:"category"`
	Provider          ProviderRef     `json:"provider"`
	FuelType          string          `json:"fuel_type"`
	Transmission      string          `json:"transmission"`
	SeatingCapacity   int             `json:"seating_capacity"`
	PricePerDay       int             `json:"price_per_day"`
	Currency          string          `json:"currency"`
	Description       string          `json:"description"`
	Location          string          `json:"location"`
	City              string          `json:"city"`
	Latitude          float64         `json:"latitude"`
	Longitude         float64         `json:"longitude"`
	DistanceKm        *float64        `json:"distance_km,omitempty"`
	MainImageURL      *string         `json:"main_image_url"`
	Images            []ImageResponse `json:"images,omitempty"` // detail view only
	RatingAvg         float64         `json:"rating_avg"`
	RatingCount       int             `json:"rating_count"`
	AvailableFrom     *string         `json:"available_from"`
	AvailableUntil    *string         `json:"available_until"`
	CreatedAt         time.Time       `json:"created_at"`

	// Owner / admin only.
	RegistrationNumber *string    `json:"registration_number,omitempty"`
	Status             string     `json:"status,omitempty"`
	StatusReason       *string    `json:"status_reason,omitempty"`
	SubmittedAt        *time.Time `json:"submitted_at,omitempty"`
	ApprovedAt         *time.Time `json:"approved_at,omitempty"`
	UpdatedAt          *time.Time `json:"updated_at,omitempty"`
}

type StatusChange struct {
	FromStatus *string   `json:"from_status"`
	ToStatus   string    `json:"to_status"`
	Reason     *string   `json:"reason"`
	ActorRole  *string   `json:"actor_role"`
	CreatedAt  time.Time `json:"created_at"`
}

func toResponse(v *Vehicle, store storage.Storage, private bool) VehicleResponse {
	r := VehicleResponse{
		ID: v.ID, Name: v.Name, Brand: v.Brand, Model: v.Model, ManufacturingYear: v.ManufacturingYear,
		Category: CategoryRef{ID: v.CategoryID, Name: v.CategoryName, Slug: v.CategorySlug},
		Provider: ProviderRef{ID: v.ProviderID, BusinessName: v.ProviderName},
		FuelType: v.FuelType, Transmission: v.Transmission, SeatingCapacity: v.SeatingCapacity,
		PricePerDay: v.PricePerDay, Currency: Currency, Description: v.Description,
		Location: v.Location, City: v.City, Latitude: v.Latitude, Longitude: v.Longitude,
		DistanceKm: v.DistanceKm, RatingAvg: v.RatingAvg, RatingCount: v.RatingCount,
		AvailableFrom:  availability.FormatDate(v.AvailableFrom),
		AvailableUntil: availability.FormatDate(v.AvailableUntil),
		CreatedAt:      v.CreatedAt,
	}
	if v.MainImageKey != nil {
		u := store.PublicURL(*v.MainImageKey)
		r.MainImageURL = &u
	}
	if private {
		r.RegistrationNumber = &v.RegistrationNumber
		r.Status, r.StatusReason = v.Status, v.StatusReason
		r.SubmittedAt, r.ApprovedAt = v.SubmittedAt, v.ApprovedAt
		r.UpdatedAt = &v.UpdatedAt
	}
	return r
}

func toImageResponses(images []Image, store storage.Storage) []ImageResponse {
	out := make([]ImageResponse, 0, len(images))
	for _, img := range images {
		out = append(out, ImageResponse{ID: img.ID, URL: store.PublicURL(img.StorageKey), IsPrimary: img.IsPrimary, SortOrder: img.SortOrder})
	}
	return out
}

func toDocumentResponse(d Document) DocumentResponse {
	return DocumentResponse{
		ID: d.ID, DocumentType: d.DocumentType, OriginalFilename: d.OriginalFilename,
		ContentType: d.ContentType, SizeBytes: d.SizeBytes, CreatedAt: d.CreatedAt,
		DownloadURL: "/api/v1/vehicles/" + d.VehicleID + "/documents/" + d.ID + "/download",
	}
}
