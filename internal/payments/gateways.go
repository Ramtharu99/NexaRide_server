package payments

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Normalized gateway states.
const (
	gwCompleted         = "completed"
	gwPending           = "pending"
	gwNotFound          = "not_found" // customer has not paid (yet)
	gwCancelled         = "cancelled"
	gwExpired           = "expired"
	gwRefunded          = "refunded"
	gwPartiallyRefunded = "partially_refunded"
	gwFailed            = "failed"
)

// Lookup is the gateway's authoritative answer about one transaction.
type Lookup struct {
	State         string
	Amount        int    // whole NPR the gateway says was paid
	TransactionID string // gateway transaction reference
	Raw           map[string]any
}

// Checkout tells the app how to send the customer to the gateway.
type Checkout struct {
	Method     string            `json:"method"`                // "redirect" (open payment_url) or "form_post"
	PaymentURL string            `json:"payment_url,omitempty"` // our auto-submitting eSewa checkout page
	FormURL    string            `json:"form_url,omitempty"`    // eSewa: POST these fields here
	Fields     map[string]string `json:"fields,omitempty"`
	ExpiresAt  time.Time         `json:"expires_at"`
}

type initiateInput struct {
	Reference   string
	Amount      int
	BookingCode string
	ReturnURL   string // our callback
	FailureURL  string
}

type gateway interface {
	name() string
	initiate(ctx context.Context, in initiateInput) (checkout Checkout, token string, err error)
	lookup(ctx context.Context, reference, token string, amount int) (*Lookup, error)
}

var errGatewayUnavailable = errors.New("payment gateway unavailable")

var httpClient = &http.Client{Timeout: 20 * time.Second}

func doJSON(req *http.Request, out any) (int, []byte, error) {
	res, err := httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%w: %v", errGatewayUnavailable, err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if out != nil && len(body) > 0 {
		_ = json.Unmarshal(body, out)
	}
	return res.StatusCode, body, nil
}

// ---------------------------------------------------------------- eSewa ePay v2

type esewa struct {
	productCode, secret, formURL, statusURL string
}

func (e *esewa) name() string { return "esewa" }

// sign implements eSewa's HMAC-SHA256 (base64) over "k1=v1,k2=v2,...".
func (e *esewa) sign(fields []string, values map[string]string) string {
	parts := make([]string, len(fields))
	for i, f := range fields {
		parts[i] = f + "=" + values[f]
	}
	m := hmac.New(sha256.New, []byte(e.secret))
	m.Write([]byte(strings.Join(parts, ",")))
	return base64.StdEncoding.EncodeToString(m.Sum(nil))
}

func (e *esewa) initiate(_ context.Context, in initiateInput) (Checkout, string, error) {
	amount := strconv.Itoa(in.Amount)
	f := map[string]string{
		"amount": amount, "tax_amount": "0", "total_amount": amount,
		"transaction_uuid": in.Reference, "product_code": e.productCode,
		"product_service_charge": "0", "product_delivery_charge": "0",
		"success_url": in.ReturnURL, "failure_url": in.FailureURL,
		"signed_field_names": "total_amount,transaction_uuid,product_code",
	}
	f["signature"] = e.sign([]string{"total_amount", "transaction_uuid", "product_code"}, f)
	return Checkout{Method: "form_post", FormURL: e.formURL, Fields: f}, "", nil
}

// verifyCallback checks the signature of the base64 "data" eSewa appends to
// success_url and returns the decoded fields.
func (e *esewa) verifyCallback(data string) (map[string]string, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(data))
	if err != nil {
		if raw, err = base64.URLEncoding.DecodeString(strings.TrimSpace(data)); err != nil {
			return nil, errors.New("esewa: callback data is not base64")
		}
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // keep numbers exactly as signed (e.g. "1000.0")
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, errors.New("esewa: callback data is not JSON")
	}
	vals := map[string]string{}
	for k, v := range m {
		vals[k] = fmt.Sprint(v)
	}
	names := strings.Split(vals["signed_field_names"], ",")
	if len(names) == 0 || vals["signature"] == "" {
		return nil, errors.New("esewa: callback is not signed")
	}
	if !hmac.Equal([]byte(e.sign(names, vals)), []byte(vals["signature"])) {
		return nil, errors.New("esewa: callback signature mismatch")
	}
	return vals, nil
}

func (e *esewa) lookup(ctx context.Context, reference, _ string, amount int) (*Lookup, error) {
	q := url.Values{"product_code": {e.productCode}, "total_amount": {strconv.Itoa(amount)}, "transaction_uuid": {reference}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.statusURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var body struct {
		Status       string  `json:"status"`
		RefID        *string `json:"ref_id"`
		TotalAmount  any     `json:"total_amount"`
		ErrorMessage string  `json:"error_message"`
	}
	code, rawBody, err := doJSON(req, &body)
	if err != nil {
		return nil, err
	}
	raw := map[string]any{}
	_ = json.Unmarshal(rawBody, &raw)
	if code >= 500 || (body.Status == "" && body.ErrorMessage != "") {
		return nil, fmt.Errorf("%w: esewa status %d %s", errGatewayUnavailable, code, body.ErrorMessage)
	}
	out := &Lookup{Raw: raw, Amount: parseAmount(body.TotalAmount)}
	if body.RefID != nil {
		out.TransactionID = *body.RefID
	}
	switch strings.ToUpper(body.Status) {
	case "COMPLETE":
		out.State = gwCompleted
	case "PENDING", "AMBIGUOUS":
		out.State = gwPending
	case "NOT_FOUND":
		out.State = gwNotFound
	case "CANCELED", "CANCELLED":
		out.State = gwCancelled
	case "FULL_REFUND":
		out.State = gwRefunded
	case "PARTIAL_REFUND":
		out.State = gwPartiallyRefunded
	default:
		return nil, fmt.Errorf("%w: esewa returned status %q (HTTP %d)", errGatewayUnavailable, body.Status, code)
	}
	return out, nil
}

// parseAmount reads eSewa amounts such as 1000, 1000.0 or "1,000.0".
func parseAmount(v any) int {
	s := strings.ReplaceAll(fmt.Sprint(v), ",", "")
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return -1
	}
	return int(f + 0.5)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
