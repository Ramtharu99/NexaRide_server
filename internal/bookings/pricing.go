package bookings

import (
	"math"
	"strconv"
	"time"
)

// Policy holds the platform pricing settings (PRD §12.1). Rental is priced per
// started 24-hour day; hourly pricing is a pending business decision (PRD §32).
type Policy struct {
	PlatformFeePercent float64 `json:"platform_fee_percent"`
	TaxPercent         float64 `json:"tax_percent"`
}

type LineItem struct {
	Code   string `json:"code"`
	Label  string `json:"label"`
	Amount int    `json:"amount"` // whole NPR; discounts are negative
}

// Price is a server-side quotation. Totals sent by the app are never trusted.
type Price struct {
	RentalDays     int        `json:"rental_days"`
	PricePerDay    int        `json:"price_per_day"`
	BaseAmount     int        `json:"base_amount"`
	ExtraFees      int        `json:"extra_fees"`
	DiscountAmount int        `json:"discount_amount"`
	ServiceFee     int        `json:"service_fee"`
	TaxAmount      int        `json:"tax_amount"`
	TotalAmount    int        `json:"total_amount"`
	ProviderPayout int        `json:"-"` // base + extras − discount; excludes platform fee and tax
	Currency       string     `json:"currency"`
	LineItems      []LineItem `json:"line_items"`
}

// RentalDays counts started 24-hour periods (minimum 1). Date-only bookings are
// whole days: 20 Dec to 22 Dec (inclusive) is 3 days.
func RentalDays(start, end time.Time) int {
	d := int(math.Ceil(end.Sub(start).Hours()/24 - 1e-9))
	if d < 1 {
		d = 1
	}
	return d
}

func percentOf(amount int, pct float64) int {
	return int(math.Round(float64(amount) * pct / 100))
}

// Calculate prices a rental. Extras and discounts are zero until delivery fees
// and promotions are defined by the business (PRD §12.2 is illustrative).
func Calculate(pricePerDay int, start, end time.Time, pol Policy) Price {
	days := RentalDays(start, end)
	p := Price{RentalDays: days, PricePerDay: pricePerDay, BaseAmount: days * pricePerDay, Currency: "NPR"}
	subtotal := p.BaseAmount + p.ExtraFees - p.DiscountAmount
	p.ProviderPayout = subtotal
	p.ServiceFee = percentOf(subtotal, pol.PlatformFeePercent)
	p.TaxAmount = percentOf(subtotal+p.ServiceFee, pol.TaxPercent)
	p.TotalAmount = subtotal + p.ServiceFee + p.TaxAmount

	p.LineItems = []LineItem{{Code: "base", Label: dayLabel(days, pricePerDay), Amount: p.BaseAmount}}
	if p.ServiceFee > 0 {
		p.LineItems = append(p.LineItems, LineItem{Code: "service_fee", Label: "Platform service fee", Amount: p.ServiceFee})
	}
	if p.TaxAmount > 0 {
		p.LineItems = append(p.LineItems, LineItem{Code: "tax", Label: "Tax", Amount: p.TaxAmount})
	}
	return p
}

func dayLabel(days, perDay int) string {
	unit := "days"
	if days == 1 {
		unit = "day"
	}
	return strconv.Itoa(days) + " " + unit + " × NPR " + strconv.Itoa(perDay)
}
