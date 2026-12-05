-- Rejoin the owner into the name. Requires the owner still exist, which the
-- foreign key guarantees.
UPDATE modules
SET name = users.username || '/' || modules.name
FROM users
WHERE users.id = modules.owner_id AND position('/' IN modules.name) = 0;

ALTER TABLE modules DROP CONSTRAINT IF EXISTS modules_owner_id_name_key;
ALTER TABLE modules ADD CONSTRAINT modules_name_key UNIQUE (name);
