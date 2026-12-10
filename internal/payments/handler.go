package payments

import (
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"nexaride-backend/internal/availability"
	"nexaride-backend/pkg/apperror"
	"nexaride-backend/pkg/middleware"
	"nexaride-backend/pkg/response"
	"nexaride-backend/pkg/validator"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// RegisterRoutes mounts PRD §21.8 and admin payments/refunds (§21.12).
// Gateway callbacks and the checkout page are public: browsers reach them
// without our token, and their input is verified with the gateway.
func (h *Handler) RegisterRoutes(api, authed, admin *gin.RouterGroup, callbackLimit gin.HandlerFunc) {
	cb := api.Group("/payments", callbackLimit)
	cb.GET("/webhooks/esewa", h.esewaCallback)
	cb.POST("/webhooks/esewa", h.esewaCallback)
	cb.GET("/checkout/:reference", h.checkoutPage)

	authed.GET("/payments/providers", h.providers)
	authed.POST("/payments/initiate", h.initiate)
	authed.POST("/payments/verify", h.verify)
	authed.GET("/payments/history", h.history)
	authed.GET("/payments/:id", h.get)
	authed.POST("/payments/:id/refund-request", h.requestRefund)

	admin.GET("/payments", h.adminList)
	admin.GET("/payments/export", h.adminExport)
	admin.GET("/payments/:id", h.adminGet)
	admin.GET("/refunds", h.listRefunds)
	admin.GET("/refunds/:id", h.getRefund)
	admin.POST("/refunds/:id/approve", h.decide("approved", "Refund approved"))
	admin.POST("/refunds/:id/reject", h.decide("rejected", "Refund rejected"))
	admin.POST("/refunds/:id/complete", h.decide("completed", "Refund marked as completed"))
}

func idParam(c *gin.Context, notFound error) (string, bool) {
	id := c.Param("id")
	if !validator.IsUUID(id) {
		response.Error(c, notFound)
		return "", false
	}
	return id, true
}

func (h *Handler) providers(c *gin.Context) {
	response.OK(c, "Payment providers", gin.H{"providers": h.svc.Providers(), "currency": "NPR"})
}

func (h *Handler) initiate(c *gin.Context) {
	var req InitiateRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	p, err := h.svc.Initiate(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Payment started. Open checkout.payment_url to pay.", p)
}

func (h *Handler) verify(c *gin.Context) {
	var req VerifyRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	p, err := h.svc.Verify(c.Request.Context(), middleware.CurrentPrincipal(c), req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Payment status: "+p.Status, p)
}

func (h *Handler) history(c *gin.Context) {
	var q HistoryQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.History(c.Request.Context(), middleware.CurrentPrincipal(c), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Payment history", page)
}

func (h *Handler) get(c *gin.Context) {
	id, ok := idParam(c, errNotFound)
	if !ok {
		return
	}
	p, err := h.svc.Get(c.Request.Context(), middleware.CurrentPrincipal(c), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Payment", p)
}

func (h *Handler) requestRefund(c *gin.Context) {
	id, ok := idParam(c, errNotFound)
	if !ok {
		return
	}
	var req RefundRequest
	if err := validator.BindJSON(c, &req); err != nil {
		response.Error(c, err)
		return
	}
	r, err := h.svc.RequestRefund(c.Request.Context(), middleware.CurrentPrincipal(c), id, req)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.Created(c, "Refund requested; an administrator will review it", r)
}

// ---------------------------------------------------------------- callbacks

func callbackParams(c *gin.Context) map[string][]string {
	_ = c.Request.ParseForm() // merges query string and form body (gateways use either)
	return c.Request.Form
}

func (h *Handler) esewaCallback(c *gin.Context) {
	p, err := h.svc.EsewaCallback(c.Request.Context(), callbackParams(c))
	h.callbackResult(c, p, err)
}

var resultPage = template.Must(template.New("result").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}}</title>{{if .DeepLink}}<meta http-equiv="refresh" content="2;url={{.DeepLink}}">{{end}}
<style>body{font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;background:#f4f5f7;margin:0;padding:48px 16px;color:#1f2933;text-align:center}
.card{max-width:420px;margin:auto;background:#fff;border-radius:14px;padding:32px}h1{font-size:22px;margin:0 0 12px}
p{color:#52606d}a.btn{display:inline-block;margin-top:16px;padding:12px 20px;border-radius:10px;background:#0b6bcb;color:#fff;text-decoration:none}</style>
</head><body><div class="card"><h1>{{.Title}}</h1><p>{{.Message}}</p>
{{if .DeepLink}}<a class="btn" href="{{.DeepLink}}">Return to NexaRide</a>{{end}}</div></body></html>`))

// callbackResult answers the browser (HTML page that opens the app) or an API
// client (JSON, when it asks for application/json).
func (h *Handler) callbackResult(c *gin.Context, p *Payment, err error) {
	if strings.Contains(c.GetHeader("Accept"), "application/json") {
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, "Payment status: "+p.Status, p)
		return
	}
	data := struct{ Title, Message, DeepLink string }{}
	status := http.StatusOK
	switch {
	case err != nil:
		status = http.StatusBadRequest
		if errors.Is(err, errGateway) {
			status = http.StatusBadGateway
		}
		data.Title, data.Message = "We could not confirm this payment", "Open NexaRide to check the payment status. If you were charged, it will be confirmed automatically."
		data.DeepLink = "nexaride://payments"
	case p.Status == StatusSuccessful:
		data.Title, data.Message = "Payment successful", "Booking "+p.BookingCode+" is paid. Returning you to NexaRide…"
	case inFlight(p.Status):
		data.Title, data.Message = "Payment is processing", "We will confirm booking "+p.BookingCode+" as soon as the payment provider does."
	default:
		data.Title, data.Message = "Payment not completed", "No money was taken for booking "+p.BookingCode+". You can try again in the app."
	}
	if p != nil {
		data.DeepLink = "nexaride://payments/" + p.ID + "?status=" + p.Status
	}
	c.Status(status)
	c.Header("Content-Type", "text/html; charset=utf-8")
	_ = resultPage.Execute(c.Writer, data)
}

var checkoutPage = template.Must(template.New("checkout").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Redirecting to eSewa…</title></head>
<body onload="document.forms[0].submit()" style="font-family:-apple-system,Helvetica,Arial,sans-serif;text-align:center;padding:48px">
<p>Redirecting to eSewa…</p>
<form method="POST" action="{{.FormURL}}">{{range $k, $v := .Fields}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<noscript><button type="submit">Continue to eSewa</button></noscript></form></body></html>`))

func (h *Handler) checkoutPage(c *gin.Context) {
	co, err := h.svc.CheckoutForm(c.Request.Context(), c.Param("reference"))
	if err != nil {
		if _, ok := apperror.As(err); !ok {
			err = apperror.NotFound("Payment not found")
		}
		ae, _ := apperror.As(err)
		c.Status(ae.Status)
		c.Header("Content-Type", "text/html; charset=utf-8")
		_ = resultPage.Execute(c.Writer, struct{ Title, Message, DeepLink string }{"Payment unavailable", ae.Message, "nexaride://payments"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "text/html; charset=utf-8")
	_ = checkoutPage.Execute(c.Writer, co)
}

// ---------------------------------------------------------------- admin

func (h *Handler) adminList(c *gin.Context) {
	var q AdminPaymentQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.AdminList(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Payments", page)
}

func (h *Handler) adminGet(c *gin.Context) {
	id, ok := idParam(c, errNotFound)
	if !ok {
		return
	}
	p, err := h.svc.AdminGet(c.Request.Context(), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Payment", p)
}

func (h *Handler) adminExport(c *gin.Context) {
	var q AdminPaymentQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	if _, _, err := q.where(); err != nil {
		response.Error(c, err)
		return
	}
	name := "nexaride-payments-" + time.Now().In(availability.Nepal).Format("20060102-150405") + ".csv"
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	c.Status(http.StatusOK)
	if err := h.svc.ExportCSV(c.Request.Context(), q, c.Writer); err != nil {
		_ = c.Error(err) // headers are already sent; log only
	}
}

func (h *Handler) listRefunds(c *gin.Context) {
	var q RefundListQuery
	if err := validator.BindQuery(c, &q); err != nil {
		response.Error(c, err)
		return
	}
	page, err := h.svc.ListRefunds(c.Request.Context(), q)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Refunds", page)
}

func (h *Handler) getRefund(c *gin.Context) {
	id, ok := idParam(c, errRefundNotFound)
	if !ok {
		return
	}
	r, err := h.svc.GetRefund(c.Request.Context(), id)
	if err != nil {
		response.Error(c, err)
		return
	}
	response.OK(c, "Refund", r)
}

func (h *Handler) decide(to, msg string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := idParam(c, errRefundNotFound)
		if !ok {
			return
		}
		var req RefundDecision
		if c.Request.ContentLength != 0 {
			if err := validator.BindJSON(c, &req); err != nil {
				response.Error(c, err)
				return
			}
		}
		r, err := h.svc.DecideRefund(c.Request.Context(), middleware.CurrentPrincipal(c), id, to, req)
		if err != nil {
			response.Error(c, err)
			return
		}
		response.OK(c, msg, r)
	}
}
