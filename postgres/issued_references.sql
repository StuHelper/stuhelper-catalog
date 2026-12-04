-- Canonical objects are retained on deactivation. Their public aliases remain
-- stable when source metadata is replaced or the object is reactivated.
ALTER TABLE catalog.objects ADD COLUMN IF NOT EXISTS public_reference uuid;

CREATE OR REPLACE FUNCTION catalog.object_reference_needs_issuance(typ text, id text) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT typ<>'school' AND id COLLATE "C" !~ '^(buaa|sports|display):[a-z_]{1,32}:[0-9a-f]{32}$'
$$;

-- The first migration fills legacy rows before enforcing immutability. On a
-- rerun every existing row already has exactly the representation it needs.
UPDATE catalog.objects SET public_reference=gen_random_uuid()
 WHERE public_reference IS NULL AND catalog.object_reference_needs_issuance(kind,id);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_object_public_reference ON catalog.objects(public_reference)
 WHERE public_reference IS NOT NULL;

CREATE OR REPLACE FUNCTION catalog.issue_public_object_reference() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  NEW.public_reference:=CASE WHEN catalog.object_reference_needs_issuance(NEW.kind,NEW.id) THEN gen_random_uuid() END;
 ELSIF NEW.public_reference IS DISTINCT FROM OLD.public_reference THEN
  RAISE EXCEPTION 'catalog public reference is immutable' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
REVOKE ALL ON FUNCTION catalog.issue_public_object_reference() FROM PUBLIC;
CREATE OR REPLACE TRIGGER issue_public_object_reference BEFORE INSERT OR UPDATE OF public_reference ON catalog.objects
 FOR EACH ROW EXECUTE FUNCTION catalog.issue_public_object_reference();
