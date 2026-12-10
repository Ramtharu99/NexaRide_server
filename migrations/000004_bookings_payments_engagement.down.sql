DROP TABLE IF EXISTS job_runs;
DROP TABLE IF EXISTS audit_logs;
DROP TABLE IF EXISTS support_attachments;
DROP TABLE IF EXISTS support_messages;
DROP TABLE IF EXISTS support_tickets;
DROP TABLE IF EXISTS favorites;
DROP TABLE IF EXISTS reviews;
DROP TABLE IF EXISTS announcements;
DROP TABLE IF EXISTS notifications;
DROP TABLE IF EXISTS device_tokens;
DROP TABLE IF EXISTS refunds;
DROP TABLE IF EXISTS payment_events;
DROP TABLE IF EXISTS payments;
DROP TABLE IF EXISTS booking_quotes;
DROP TABLE IF EXISTS booking_status_history;
DROP TABLE IF EXISTS bookings;
-- btree_gist is left installed; other objects may use it.
