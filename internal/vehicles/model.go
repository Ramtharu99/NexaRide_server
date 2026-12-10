// Package vehicles implements vehicle listings, their lifecycle and approval,
// media (images/documents) and search (PRD §8, §9, §15).
package vehicles

import "time"

// Listing statuses (PRD §8.4).
const (
	StatusDraft           = "draft"
	StatusPendingApproval = "pending_approval"
	StatusApproved        = "approved"
	StatusRejected        = "rejected"
	StatusSuspended       = "suspended"
	StatusInactive        = "inactive"
)

const (
	maxImagesPerVehicle = 10
	maxImageBytes       = 5 << 20  // 5 MiB
	maxDocumentBytes    = 10 << 20 // 10 MiB
	Currency            = "NPR"
)

// Nepal bounding box: listings must be located in the initial market (PRD §23.5).
const (
	minLat, maxLat = 26.3, 30.5
	minLng, maxLng = 80.0, 88.3
)

type Vehicle struct {
	ID                 string
	ProviderID         string
	ProviderName       string
	CategoryID         string
	CategoryName       string
	CategorySlug       string
	Name               string
	Brand              string
	Model              string
	ManufacturingYear  int
	RegistrationNumber string
	FuelType           string
	Transmission       string
	SeatingCapacity    int
	PricePerDay        int
	Description        string
	Location           string
	City               string
	Latitude           float64
	Longitude          float64
	AvailableFrom      *time.Time
	AvailableUntil     *time.Time
	Status             string
	StatusReason       *string
	RatingAvg          float64
	RatingCount        int
	BookingCount       int
	SubmittedAt        *time.Time
	ApprovedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
	MainImageKey       *string
	DistanceKm         *float64
}

type Image struct {
	ID          string
	VehicleID   string
	StorageKey  string
	ContentType string
	SizeBytes   int64
	IsPrimary   bool
	SortOrder   int
	CreatedAt   time.Time
}

type Document struct {
	ID               string
	VehicleID        string
	DocumentType     string
	StorageKey       string
	OriginalFilename string
	ContentType      string
	SizeBytes        int64
	CreatedAt        time.Time
}
