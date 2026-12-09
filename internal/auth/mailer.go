package auth

import (
	"context"
	"fmt"
	"html"
	"time"

	"nexaride-backend/pkg/mail"
)

// Mailer renders and sends the auth emails.
type Mailer struct {
	sender  mail.Sender
	appName string
}

func NewMailer(sender mail.Sender, appName string) *Mailer {
	return &Mailer{sender: sender, appName: appName}
}

func (m *Mailer) SendVerificationOTP(ctx context.Context, to, name, code string, ttl time.Duration) error {
	mins := int(ttl.Minutes())
	subject := fmt.Sprintf("%s is your %s verification code", code, m.appName)
	text := fmt.Sprintf(
		"Hi %s,\n\nYour %s verification code is: %s\n\nIt expires in %d minutes. "+
			"If you did not create an account, you can ignore this email.\n\n— The %s team\n",
		name, m.appName, code, mins, m.appName)
	htmlBody := fmt.Sprintf(`<!DOCTYPE html>
<html><body style="margin:0;padding:24px;background:#f4f5f7;font-family:-apple-system,Segoe UI,Helvetica,Arial,sans-serif;color:#1f2933">
<table role="presentation" width="100%%" cellspacing="0" cellpadding="0"><tr><td align="center">
<table role="presentation" width="480" cellspacing="0" cellpadding="0" style="background:#ffffff;border-radius:12px;padding:32px">
<tr><td>
<h2 style="margin:0 0 16px">Verify your email</h2>
<p style="margin:0 0 16px">Hi %s,</p>
<p style="margin:0 0 24px">Enter this code in the %s app to verify your email address:</p>
<p style="margin:0 0 24px;font-size:32px;font-weight:700;letter-spacing:8px;text-align:center">%s</p>
<p style="margin:0 0 8px;color:#52606d">This code expires in %d minutes.</p>
<p style="margin:0;color:#52606d">If you did not create an account, you can ignore this email.</p>
</td></tr></table></td></tr></table>
</body></html>`, html.EscapeString(name), html.EscapeString(m.appName), code, mins)

	return m.sender.Send(ctx, mail.Message{To: to, Subject: subject, Text: text, HTML: htmlBody})
}

func (m *Mailer) SendPasswordReset(ctx context.Context, to, name, link string) error {
	text := fmt.Sprintf(
		"Hi %s,\n\nUse the link below to reset your %s password:\n\n%s\n\n"+
			"If you did not request this, you can ignore this email.\n",
		name, m.appName, link)
	htmlBody := fmt.Sprintf(`<p>Hi %s,</p><p>Use the link below to reset your %s password:</p><p><a href="%s">Reset password</a></p><p>If you did not request this, you can ignore this email.</p>`,
		html.EscapeString(name), html.EscapeString(m.appName), html.EscapeString(link))
	return m.sender.Send(ctx, mail.Message{To: to, Subject: m.appName + " password reset", Text: text, HTML: htmlBody})
}
