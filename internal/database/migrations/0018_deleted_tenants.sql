-- When the tenant was deleted. For those from before this it is the time of
-- this change, because nobody knows the real one.
ALTER TABLE tenant_names ADD deleted_at timestamptz;
UPDATE tenant_names n SET deleted_at = now() WHERE NOT EXISTS (SELECT FROM tenants t WHERE t.name = n.name);
