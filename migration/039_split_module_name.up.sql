-- Store the owner and the module name as two values rather than one joined
-- string.
--
-- modules.name held "owner/module". That is the direct cause of the wrong
-- Module.name on the buf wire, where the module alone is expected and the owner
-- travels separately: sending the joined form made a client build the full name
-- as host/owner/owner/module.
--
-- The owner was already here, in owner_id. The name column simply carried it a
-- second time, in a form that had to be parsed to be used and that would need
-- rewriting across every row if an owner were ever renamed.
--
-- Nothing is deployed, so this rewrites in place rather than carrying both
-- forms through a migration window.
UPDATE modules
SET name = substring(name FROM position('/' IN name) + 1)
WHERE position('/' IN name) > 0;

-- The old constraint made a module name unique across the whole registry, which
-- was only correct because the owner was baked into the value. With the bare
-- name, two owners may each have a module called "foo".
ALTER TABLE modules DROP CONSTRAINT IF EXISTS modules_name_key;
ALTER TABLE modules ADD CONSTRAINT modules_owner_id_name_key UNIQUE (owner_id, name);
