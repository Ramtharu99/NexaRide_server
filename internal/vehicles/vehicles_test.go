package vehicles

import (
	"strings"
	"testing"

	"nexaride-backend/pkg/storage"
)

func TestNormalizeRegistration(t *testing.T) {
	if got := normalizeRegistration("  ba 2  pa   1234 "); got != "BA 2 PA 1234" {
		t.Fatalf("got %q", got)
	}
}

func TestCleanFilename(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":       "passwd",
		`C:\Users\ram\blue.pdf`:  "blue.pdf",
		"bad\"name\n.pdf":        "badname.pdf",
		"":                       "document",
		strings.Repeat("a", 300): strings.Repeat("a", 200),
	}
	for in, want := range cases {
		if got := cleanFilename(in); got != want {
			t.Errorf("cleanFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestApplyPartialUpdate(t *testing.T) {
	v := &Vehicle{Name: "Old", PricePerDay: 3000, RegistrationNumber: "BA 1 PA 1"}
	name, price, reg := "  New name ", 4500, "ba 2 pa 9"
	apply(v, UpdateRequest{Name: &name, PricePerDay: &price, RegistrationNumber: &reg})
	if v.Name != "New name" || v.PricePerDay != 4500 || v.RegistrationNumber != "BA 2 PA 9" {
		t.Fatalf("unexpected %+v", v)
	}
	apply(v, UpdateRequest{})
	if v.Name != "New name" {
		t.Fatal("empty update must not change fields")
	}
}

func TestPrivateFieldsHiddenFromPublic(t *testing.T) {
	store, _ := storage.NewLocal(t.TempDir(), "http://x/media")
	key := "vehicles/1/images/a.jpg"
	v := &Vehicle{ID: "1", RegistrationNumber: "BA 1 PA 1", Status: StatusApproved, MainImageKey: &key}

	pub := toResponse(v, store, false)
	if pub.RegistrationNumber != nil || pub.Status != "" {
		t.Fatal("public response must not expose registration number or status")
	}
	if pub.MainImageURL == nil || *pub.MainImageURL != "http://x/media/"+key {
		t.Fatalf("bad image URL %v", pub.MainImageURL)
	}
	if own := toResponse(v, store, true); own.RegistrationNumber == nil || own.Status != StatusApproved {
		t.Fatal("owner response must include private fields")
	}
}

func TestSortOrdersAreWhitelisted(t *testing.T) {
	for _, s := range []string{"newest", "price_asc", "price_desc", "rating", "popular", "distance"} {
		if sortOrders[s] == "" {
			t.Errorf("missing sort %q", s)
		}
		if !strings.HasSuffix(sortOrders[s], "v.id") {
			t.Errorf("sort %q needs a unique tiebreaker for stable pagination", s)
		}
	}
}
