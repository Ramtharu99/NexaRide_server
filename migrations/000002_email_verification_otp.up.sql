-- Email verification switches from link tokens to 6-digit one-time codes (OTP).
-- Codes are short, so the hash (HMAC of user_id + code) is no longer globally unique,
-- and failed attempts are counted to stop brute force.
ALTER TABLE email_verifications DROP CONSTRAINT IF EXISTS email_verifications_token_hash_key;
ALTER TABLE email_verifications ADD COLUMN attempts INT NOT NULL DEFAULT 0;

-- Outstanding link tokens cannot be used with the new flow.
UPDATE email_verifications SET used_at = now() WHERE used_at IS NULL;
