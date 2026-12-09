ALTER TABLE email_verifications DROP COLUMN IF EXISTS attempts;
DELETE FROM email_verifications;
ALTER TABLE email_verifications ADD CONSTRAINT email_verifications_token_hash_key UNIQUE (token_hash);
