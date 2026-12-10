package availability

import (
	"testing"
	"time"
)

func TestParseStartEnd(t *testing.T) {
	start, err := ParseStart("2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 20, 0, 0, 0, 0, Nepal); !start.Equal(want) {
		t.Fatalf("start = %v, want %v", start, want)
	}
	end, err := ParseEnd("2026-12-20")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 12, 21, 0, 0, 0, 0, Nepal); !end.Equal(want) {
		t.Fatalf("date-only end must be inclusive: got %v, want %v", end, want)
	}
	ts, err := ParseEnd("2026-12-20T10:00:00+05:45")
	if err != nil || ts.Hour() != 10 {
		t.Fatalf("RFC3339 end: %v %v", ts, err)
	}
	if _, err := ParseStart("20/12/2026"); err == nil {
		t.Fatal("expected error for bad format")
	}
}

func TestParseRange(t *testing.T) {
	if _, _, err := ParseRange("2026-12-20", "2026-12-20"); err != nil {
		t.Fatalf("same-day range should be valid (inclusive end): %v", err)
	}
	if _, _, err := ParseRange("2026-12-20T10:00:00Z", "2026-12-20T09:00:00Z"); err == nil {
		t.Fatal("end before start must fail")
	}
	if _, _, err := ParseRange("2026-01-01", "2027-06-01"); err == nil {
		t.Fatal("over-long range must fail")
	}
	if _, _, err := ParseRange("", "2026-12-20"); err == nil {
		t.Fatal("missing start must fail")
	}
}

func TestFreeSQLUsesPlaceholders(t *testing.T) {
	sql := FreeSQL("$7", "$8")
	for _, want := range []string{"bd.start_at < $8", "bd.end_at > $7", "$7 >=", "$8 <="} {
		if !contains(sql, want) {
			t.Errorf("FreeSQL missing %q", want)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
