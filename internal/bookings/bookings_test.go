package bookings

import (
	"strings"
	"testing"
	"time"

	"nexaride-backend/internal/availability"
)

func TestRentalDays(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	day := func(s string, end bool) time.Time {
		var v time.Time
		var err error
		if end {
			v, err = availability.ParseEnd(s)
		} else {
			v, err = availability.ParseStart(s)
		}
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name       string
		start, end time.Time
		want       int
	}{
		{"exactly one day", at("2026-12-20T10:00:00+05:45"), at("2026-12-21T10:00:00+05:45"), 1},
		{"a few hours", at("2026-12-20T10:00:00+05:45"), at("2026-12-20T14:00:00+05:45"), 1},
		{"one hour into day two", at("2026-12-20T10:00:00+05:45"), at("2026-12-21T11:00:00+05:45"), 2},
		{"dates inclusive", day("2026-12-20", false), day("2026-12-22", true), 3},
		{"same date", day("2026-12-20", false), day("2026-12-20", true), 1},
	}
	for _, c := range cases {
		if got := RentalDays(c.start, c.end); got != c.want {
			t.Errorf("%s: got %d days, want %d", c.name, got, c.want)
		}
	}
}

func TestCalculate(t *testing.T) {
	start, _ := availability.ParseStart("2026-12-20")
	end, _ := availability.ParseEnd("2026-12-22")

	// PRD §12.2: NPR 3,000/day × 3 days = 9,000 (no fees configured).
	p := Calculate(3000, start, end, Policy{})
	if p.BaseAmount != 9000 || p.TotalAmount != 9000 || p.ProviderPayout != 9000 || len(p.LineItems) != 1 {
		t.Fatalf("plain: %+v", p)
	}

	// 10% platform fee, 13% tax on (base + fee).
	p = Calculate(3000, start, end, Policy{PlatformFeePercent: 10, TaxPercent: 13})
	if p.ServiceFee != 900 || p.TaxAmount != 1287 || p.TotalAmount != 11187 || p.ProviderPayout != 9000 {
		t.Fatalf("with fees: %+v", p)
	}
	if len(p.LineItems) != 3 || !strings.Contains(p.LineItems[0].Label, "3 days") {
		t.Fatalf("line items: %+v", p.LineItems)
	}
}

func TestNewCode(t *testing.T) {
	seen := map[string]bool{}
	for range 1000 {
		c := newCode()
		if len(c) != 11 || !strings.HasPrefix(c, "NR-") || strings.ContainsAny(c[3:], "01IO") {
			t.Fatalf("bad code %q", c)
		}
		seen[c] = true
	}
	if len(seen) < 999 {
		t.Fatalf("codes collide too often: %d unique of 1000", len(seen))
	}
}
