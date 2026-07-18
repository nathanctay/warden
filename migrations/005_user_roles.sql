-- 005_user_roles: schema/data migration is applied by store.migrate005UserRoles
-- (see internal/store/migrate_user_roles.go). This file is the migration sentinel.
-- Recorded checksum = SHA-256(sentinel body || 0x00 || migrate005ImplVersion).
SELECT 1;
