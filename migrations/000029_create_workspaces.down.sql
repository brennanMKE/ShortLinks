-- Refuses while any workspace exists: dropping the tables would leave links
-- owned by rows nothing can manage.
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM users WHERE kind = 'workspace') THEN
        RAISE EXCEPTION 'migration 000029 down aborted: workspaces exist; no change was made. Then: migrate force 29';
    END IF;
END
$$;
DROP TABLE IF EXISTS workspace_members;
DROP TABLE IF EXISTS workspaces;
ALTER TABLE users DROP CONSTRAINT IF EXISTS users_kind_valid, DROP COLUMN IF EXISTS kind;
