package payments

import (
	"context"
	"errors"
	"net/url"

	"nexaride-backend/pkg/apperror"
)

// Gateway callbacks are untrusted input: they only tell us which payment to
// look at. The outcome always comes from the gateway's status API (PRD §13.5).

// EsewaCallback handles eSewa's redirect to success_url (?data=<base64 signed JSON>)
// or failure_url (?result=failure&ref=<reference>).
func (s *Service) EsewaCallback(ctx context.Context, params url.Values) (*Payment, error) {
	if s.esewa == nil {
		return nil, apperror.NotFound("eSewa is not configured")
	}
	if data := params.Get("data"); data != "" {
		vals, err := s.esewa.verifyCallback(data)
		if err != nil {
			recordEvent(ctx, s.db, nil, "callback", "esewa_rejected", map[string]string{"error": err.Error()})
			return nil, apperror.BadRequest("Invalid eSewa callback")
		}
		pay, err := getPayment(ctx, s.db, "p.reference = $1 AND p.provider = 'esewa'", vals["transaction_uuid"], false)
		if err != nil {
			return nil, err
		}
		recordEvent(ctx, s.db, &pay.ID, "callback", "esewa_success_redirect", vals)
		return s.reconcile(ctx, pay.ID, "callback", false)
	}
	ref := params.Get("ref")
	if ref == "" {
		return nil, apperror.BadRequest("Missing payment reference")
	}
	pay, err := getPayment(ctx, s.db, "p.reference = $1 AND p.provider = 'esewa'", ref, false)
	if err != nil {
		return nil, err
	}
	recordEvent(ctx, s.db, &pay.ID, "callback", "esewa_failure_redirect", map[string]string{"result": params.Get("result")})
	return s.reconcile(ctx, pay.ID, "callback", true)
}

func (s *Service) CheckoutForm(ctx context.Context, reference string) (*Checkout, error) {
	pay, err := getPayment(ctx, s.db, "p.reference = $1", reference, false)
	if err != nil {
		return nil, err
	}
	pay = s.withCheckout(pay)
	if pay.Checkout == nil {
		return nil, apperror.Conflict("This payment is no longer open (status: " + pay.Status + ")")
	}
	if pay.Provider != "esewa" {
		return nil, errors.New("checkout page is only used for eSewa")
	}
	return pay.Checkout, nil
}
