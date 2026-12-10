package notifications

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	maxPushAttempts = 5
	pushBatchSize   = 50
	pushLease       = 2 * time.Minute // a claimed row is retried after this if the process dies mid-send
	pushStaleAfter  = 24 * time.Hour  // do not push very old notifications (they stay in the in-app list)
	pollInterval    = 3 * time.Second
)

// Dispatcher delivers pending notifications as pushes. With a nil Pusher
// (FCM not configured) notifications are still stored and listed in the app;
// they are marked push_status = 'disabled'.
type Dispatcher struct {
	db     *pgxpool.Pool
	pusher Pusher
}

func NewDispatcher(db *pgxpool.Pool, pusher Pusher) *Dispatcher {
	return &Dispatcher{db: db, pusher: pusher}
}

// Run delivers pushes until ctx is cancelled.
func (d *Dispatcher) Run(ctx context.Context) {
	t := time.NewTicker(pollInterval)
	defer t.Stop()
	for {
		for {
			n, err := d.DeliverBatch(ctx)
			if err != nil && ctx.Err() == nil {
				slog.Error("push dispatch failed", "error", err)
			}
			if n < pushBatchSize || err != nil {
				break
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
			time.Sleep(200 * time.Millisecond) // let the sender's transaction commit
		}
	}
}

type claimed struct {
	id, userID, typ, title, body string
	entityType, entityID         *string
	attempts                     int
	createdAt                    time.Time
}

// DeliverBatch claims up to pushBatchSize due notifications and pushes them.
// FOR UPDATE SKIP LOCKED lets several API instances share the queue safely.
func (d *Dispatcher) DeliverBatch(ctx context.Context) (int, error) {
	rows, err := d.db.Query(ctx, `
		UPDATE notifications SET push_attempts = push_attempts + 1, next_attempt_at = now() + $2::interval
		WHERE id IN (
			SELECT id FROM notifications
			WHERE push_status = 'pending' AND next_attempt_at <= now()
			ORDER BY next_attempt_at LIMIT $1
			FOR UPDATE SKIP LOCKED)
		RETURNING id, user_id, type, title, body, entity_type, entity_id::text, push_attempts, created_at`,
		pushBatchSize, pushLease.String())
	if err != nil {
		return 0, err
	}
	batch, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (claimed, error) {
		var c claimed
		return c, r.Scan(&c.id, &c.userID, &c.typ, &c.title, &c.body, &c.entityType, &c.entityID, &c.attempts, &c.createdAt)
	})
	if err != nil {
		return 0, err
	}
	for _, c := range batch {
		if ctx.Err() != nil {
			break
		}
		d.deliver(ctx, c)
	}
	return len(batch), nil
}

func (d *Dispatcher) finish(ctx context.Context, id, status string, pushErr *string) {
	_, err := d.db.Exec(ctx, `UPDATE notifications SET push_status = $2, push_error = $3,
		sent_at = CASE WHEN $2 = 'sent' THEN now() ELSE sent_at END WHERE id = $1`, id, status, pushErr)
	if err != nil {
		slog.Error("push status update failed", "notification", id, "error", err)
	}
}

func (d *Dispatcher) deliver(ctx context.Context, c claimed) {
	if d.pusher == nil {
		d.finish(ctx, c.id, "disabled", nil)
		return
	}
	if time.Since(c.createdAt) > pushStaleAfter {
		msg := "stale: not pushed after 24h"
		d.finish(ctx, c.id, "failed", &msg)
		return
	}
	rows, err := d.db.Query(ctx, `SELECT id, token FROM device_tokens WHERE user_id = $1`, c.userID)
	if err != nil {
		slog.Error("push: load devices failed", "error", err)
		return // lease expires and the row is retried
	}
	type device struct{ id, token string }
	devices, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (device, error) {
		var dv device
		return dv, r.Scan(&dv.id, &dv.token)
	})
	if err != nil {
		return
	}
	if len(devices) == 0 {
		d.finish(ctx, c.id, "no_devices", nil)
		return
	}

	var unread int
	_ = d.db.QueryRow(ctx, `SELECT count(*) FROM notifications WHERE user_id = $1 AND read_at IS NULL`, c.userID).Scan(&unread)
	data := map[string]string{"notification_id": c.id, "type": c.typ, "deep_link": DeepLink(c.entityType, c.entityID)}
	if c.entityType != nil {
		data["entity_type"] = *c.entityType
	}
	if c.entityID != nil {
		data["entity_id"] = *c.entityID
	}
	msg := PushMessage{Title: c.title, Body: c.body, Data: data, Badge: unread}

	sent, invalid := 0, 0
	var lastErr error
	for _, dv := range devices {
		sendCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := d.pusher.Push(sendCtx, dv.token, msg)
		cancel()
		switch {
		case err == nil:
			sent++
		case errors.Is(err, ErrInvalidToken):
			invalid++
			if _, err := d.db.Exec(ctx, `DELETE FROM device_tokens WHERE id = $1`, dv.id); err != nil {
				slog.Error("push: remove invalid token failed", "error", err)
			}
		default:
			lastErr = err
		}
	}

	switch {
	case sent > 0:
		d.finish(ctx, c.id, "sent", nil)
	case invalid == len(devices):
		d.finish(ctx, c.id, "no_devices", nil)
	case c.attempts >= maxPushAttempts:
		e := lastErr.Error()
		d.finish(ctx, c.id, "failed", &e)
	default:
		// Temporary failure: back off 30s, 1m, 2m, 4m ...
		backoff := time.Duration(30*math.Pow(2, float64(c.attempts-1))) * time.Second
		e := lastErr.Error()
		if _, err := d.db.Exec(ctx, `UPDATE notifications SET next_attempt_at = now() + $2::interval, push_error = $3 WHERE id = $1`,
			c.id, backoff.String(), e); err != nil {
			slog.Error("push: schedule retry failed", "error", err)
		}
		slog.Warn("push failed, will retry", "notification", c.id, "attempt", c.attempts, "error", lastErr)
	}
}
