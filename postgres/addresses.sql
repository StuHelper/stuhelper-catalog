-- Reservations survive object removal, merges and projection retirement.
CREATE TABLE IF NOT EXISTS catalog.addresses (
 school_id text NOT NULL, kind text NOT NULL CHECK(kind IN ('course','teacher')),
 address text NOT NULL, object_id text NOT NULL, base text NOT NULL, current boolean NOT NULL DEFAULT false,
 PRIMARY KEY(school_id,kind,address)
);
ALTER TABLE catalog.addresses DROP CONSTRAINT IF EXISTS addresses_check;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_current_address ON catalog.addresses(object_id) WHERE current;
CREATE INDEX IF NOT EXISTS catalog_address_base ON catalog.addresses(object_id,base);
DROP TABLE IF EXISTS catalog.address_usage;
CREATE TABLE IF NOT EXISTS catalog.address_migration_receipt (
 version integer PRIMARY KEY, migrated_at timestamptz NOT NULL, teachers bigint NOT NULL, courses bigint NOT NULL
);

CREATE OR REPLACE FUNCTION catalog.is_opaque_address(typ text, addr text) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT addr COLLATE "C" ~ ('^'||typ||'-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$')
$$;

CREATE OR REPLACE FUNCTION catalog.assign_address(school text, typ text, obj text, preferred text) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE candidate text; reserved text; n integer;
BEGIN
 SELECT address INTO reserved FROM catalog.addresses
  WHERE object_id=obj AND base=preferred AND (preferred<>'' OR catalog.is_opaque_address(typ,address))
  ORDER BY current DESC,address LIMIT 1;
 IF reserved IS NULL THEN
  FOR n IN 1..128 LOOP
   IF preferred='' THEN
    candidate:=typ||'-'||replace(gen_random_uuid()::text,'-','');
   ELSE
    candidate:=preferred || CASE WHEN n=1 THEN '' ELSE '-'||n::text END;
   END IF;
   INSERT INTO catalog.addresses(school_id,kind,address,object_id,base)
    VALUES(school,typ,candidate,obj,preferred) ON CONFLICT DO NOTHING RETURNING address INTO reserved;
   EXIT WHEN reserved IS NOT NULL;
  END LOOP;
  IF reserved IS NULL THEN RAISE EXCEPTION 'catalog address allocation exhausted' USING ERRCODE='53000'; END IF;
 END IF;
 UPDATE catalog.addresses SET current=false WHERE object_id=obj AND current AND address<>reserved;
 UPDATE catalog.addresses SET current=true WHERE object_id=obj AND address=reserved AND NOT current;
END $$;
REVOKE ALL ON FUNCTION catalog.assign_address(text,text,text,text) FROM PUBLIC;

CREATE OR REPLACE FUNCTION catalog.course_address_base(code text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
 SELECT CASE WHEN code COLLATE "C" ~ '^[A-Za-z0-9._~-]{1,128}$' AND code NOT IN ('.','..') THEN code ELSE '' END
$$;

CREATE OR REPLACE FUNCTION catalog.publish_object_address(school text, typ text, obj text, preferred text, data jsonb) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 PERFORM catalog.assign_address(school,typ,obj,preferred);
 IF typ='course' THEN
  INSERT INTO catalog.addresses(school_id,kind,address,object_id,base)
   SELECT school,typ,code,obj,code FROM catalog.former_address_bases(data) AS code
   ON CONFLICT DO NOTHING;
 END IF;
END $$;
REVOKE ALL ON FUNCTION catalog.publish_object_address(text,text,text,text,jsonb) FROM PUBLIC;

CREATE OR REPLACE FUNCTION catalog.former_address_bases(data jsonb) RETURNS SETOF text
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT catalog.course_address_base(value)
 FROM jsonb_array_elements_text(COALESCE(NULLIF(data->'former_codes','null'),'[]'))
 WHERE catalog.course_address_base(value)<>''
$$;

CREATE OR REPLACE FUNCTION catalog.sync_source_address() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF TG_OP='UPDATE' AND OLD.data->'object'->'code' IS NOT DISTINCT FROM NEW.data->'object'->'code'
  AND OLD.data->'object'->'former_codes' IS NOT DISTINCT FROM NEW.data->'object'->'former_codes' THEN RETURN NULL; END IF;
 -- Source-only directories publish on each write. A managed directory publishes
 -- only with its head, including the first managed import.
 IF EXISTS(SELECT FROM catalog.projection_heads WHERE school_id=NEW.school_id)
  OR EXISTS(SELECT FROM catalog.projection_imports WHERE school_id=NEW.school_id AND state<>'complete')
 THEN RETURN NULL; END IF;
 PERFORM catalog.publish_object_address(NEW.school_id,NEW.kind,NEW.id,
  CASE WHEN NEW.kind='course' THEN catalog.course_address_base(NEW.data->'object'->>'code') ELSE '' END,NEW.data->'object');
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION catalog.sync_source_address() FROM PUBLIC;
CREATE OR REPLACE TRIGGER reserve_public_address AFTER INSERT OR UPDATE ON catalog.objects
 FOR EACH ROW WHEN (NEW.kind IN ('course','teacher')) EXECUTE FUNCTION catalog.sync_source_address();

DROP TRIGGER IF EXISTS reserve_sport_address ON catalog.projection_objects;
DROP FUNCTION IF EXISTS catalog.sync_sport_address();
DROP FUNCTION IF EXISTS catalog.reserve_sport_address(bigint,text,text);
DROP FUNCTION IF EXISTS catalog.reserve_source_address(text,text,text,jsonb);

CREATE OR REPLACE FUNCTION catalog.publish_projection_addresses(ver bigint) RETURNS void
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
DECLARE r record;
BEGIN
 FOR r IN
  WITH sports AS (
   SELECT 'sports:course:'||substr(encode(sha256(convert_to(g.school_id,'UTF8')||decode('00','hex')||convert_to(p->>'key','UTF8')),'hex'),1,32) AS id,
    CASE WHEN (p->>'key') COLLATE "C" ~ '^[A-Za-z0-9._~-]{1,32}$' THEN 'sport-'||(p->>'key') ELSE '' END AS base
   FROM catalog.projection_generations g, LATERAL jsonb_array_elements(g.policy->'sports'->'projects') p
   WHERE g.version=ver
  ), visible AS (
   SELECT o.school_id,o.kind,o.id,o.data,
    CASE WHEN o.kind='course' THEN COALESCE(s.base,catalog.course_address_base(o.data->>'code')) ELSE '' END AS base
   FROM catalog.projection_objects o LEFT JOIN sports s ON s.id=o.id
   WHERE o.version=ver AND o.visible AND o.kind IN('course','teacher')
  )
  SELECT v.* FROM visible v
  WHERE NOT EXISTS(SELECT FROM catalog.addresses a WHERE a.object_id=v.id AND a.current AND a.base=v.base)
   OR v.kind='course' AND EXISTS(
    SELECT FROM catalog.former_address_bases(v.data) AS code
    WHERE NOT EXISTS(SELECT FROM catalog.addresses a WHERE a.school_id=v.school_id AND a.kind='course' AND a.address=code)
   )
  ORDER BY v.id COLLATE "C"
 LOOP
  PERFORM catalog.publish_object_address(r.school_id,r.kind,r.id,r.base,r.data);
 END LOOP;
END $$;
REVOKE ALL ON FUNCTION catalog.publish_projection_addresses(bigint) FROM PUBLIC;

CREATE OR REPLACE FUNCTION catalog.sync_projection_addresses() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM catalog.publish_projection_addresses(NEW.version);
 RETURN NULL;
END $$;
REVOKE ALL ON FUNCTION catalog.sync_projection_addresses() FROM PUBLIC;
CREATE OR REPLACE TRIGGER publish_directory_addresses AFTER INSERT OR UPDATE OF version ON catalog.projection_heads
 FOR EACH ROW EXECUTE FUNCTION catalog.sync_projection_addresses();

DO $$ DECLARE r record;
BEGIN
 IF NOT EXISTS(SELECT FROM catalog.address_migration_receipt WHERE version=1) THEN
  FOR r IN SELECT * FROM catalog.objects o WHERE o.kind IN ('course','teacher')
   AND NOT EXISTS(SELECT FROM catalog.projection_heads h WHERE h.school_id=o.school_id)
   AND NOT EXISTS(SELECT FROM catalog.projection_imports i WHERE i.school_id=o.school_id AND i.state<>'complete')
   ORDER BY EXISTS(SELECT FROM catalog.redirects WHERE alias_id=id),id COLLATE "C" LOOP
   PERFORM catalog.publish_object_address(r.school_id,r.kind,r.id,
    CASE WHEN r.kind='course' THEN catalog.course_address_base(r.data->'object'->>'code') ELSE '' END,r.data->'object');
  END LOOP;
  INSERT INTO catalog.address_migration_receipt SELECT 1,clock_timestamp(),count(*) FILTER(WHERE kind='teacher'),count(*) FILTER(WHERE kind='course') FROM catalog.addresses WHERE current;
 END IF;
 IF NOT EXISTS(SELECT FROM catalog.address_migration_receipt WHERE version=2) THEN
  -- Existing reservations are permanent. Restore current links from the actual
  -- public head, including schools whose source import did not finish.
  FOR r IN SELECT version FROM catalog.projection_heads LOOP
   PERFORM catalog.publish_projection_addresses(r.version);
  END LOOP;
  INSERT INTO catalog.address_migration_receipt SELECT 2,clock_timestamp(),count(*) FILTER(WHERE kind='teacher'),count(*) FILTER(WHERE kind='course') FROM catalog.addresses WHERE current;
 END IF;
 IF NOT EXISTS(SELECT FROM catalog.address_migration_receipt WHERE version=3) THEN
  FOR r IN SELECT school_id,kind,object_id,base FROM catalog.addresses
   WHERE current AND base='' AND NOT catalog.is_opaque_address(kind,address)
   ORDER BY object_id COLLATE "C" LOOP
   PERFORM catalog.assign_address(r.school_id,r.kind,r.object_id,r.base);
  END LOOP;
  INSERT INTO catalog.address_migration_receipt SELECT 3,clock_timestamp(),count(*) FILTER(WHERE kind='teacher'),count(*) FILTER(WHERE kind='course') FROM catalog.addresses WHERE current;
 END IF;
 IF NOT EXISTS(SELECT FROM pg_constraint WHERE conrelid='catalog.addresses'::regclass AND conname='catalog_address_format') THEN
  ALTER TABLE catalog.addresses ADD CONSTRAINT catalog_address_format CHECK(
   NOT current OR (kind='course' AND base<>'') OR catalog.is_opaque_address(kind,address)
  );
 END IF;
END $$;

CREATE OR REPLACE FUNCTION catalog.address_field(obj text) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT COALESCE((SELECT jsonb_build_object('address_id',address) FROM catalog.addresses WHERE object_id=obj AND current),'{}'::jsonb)
$$;

CREATE OR REPLACE FUNCTION catalog.address_refs(refs jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT COALESCE(jsonb_agg(r.value || catalog.address_field(r.value->>'id') ORDER BY r.ord),'[]'::jsonb)
 FROM jsonb_array_elements(refs) WITH ORDINALITY AS r(value,ord)
$$;
