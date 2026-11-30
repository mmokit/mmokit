-- Restricts an operator's sessions to changing their own password.
--
-- Set on the first-run operator, whose random credential was printed to
-- stderr or written to --admin-bootstrap-file, and cleared when that
-- operator changes the password. It replaces the seeded admin/admin
-- operator (MOD-0.9).
--
-- DEFAULT FALSE leaves every existing operator unrestricted.
ALTER TABLE engine.admin_operators
    ADD COLUMN IF NOT EXISTS must_change_password BOOLEAN NOT NULL DEFAULT FALSE;
