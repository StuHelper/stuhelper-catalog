CREATE SCHEMA IF NOT EXISTS catalog;

CREATE TABLE IF NOT EXISTS catalog.list_cursor_key (
 singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
 key bytea NOT NULL CHECK (octet_length(key) = 32)
);
INSERT INTO catalog.list_cursor_key(key)
 VALUES (sha256(uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid())))
 ON CONFLICT (singleton) DO NOTHING;
REVOKE ALL ON catalog.list_cursor_key FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.recent_courses (
 owner text NOT NULL, course_id text NOT NULL, visited_at timestamptz NOT NULL,
 PRIMARY KEY(owner,course_id)
);
CREATE INDEX IF NOT EXISTS catalog_recent_courses_owner ON catalog.recent_courses(owner,visited_at DESC,course_id);
CREATE INDEX IF NOT EXISTS catalog_recent_courses_expiry ON catalog.recent_courses(visited_at,owner,course_id);
REVOKE ALL ON TABLE catalog.recent_courses FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.objects (
 id text PRIMARY KEY, school_id text NOT NULL, kind text NOT NULL, name text NOT NULL,
 department_id text NOT NULL, category_id text NOT NULL, nature_id text NOT NULL,
 course_id text NOT NULL, term_id text NOT NULL, term_course_id text NOT NULL,
 class_id text NOT NULL, teacher_id text NOT NULL, data jsonb NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_term_course_unique ON catalog.objects(course_id,term_id) WHERE kind='term_course';
CREATE UNIQUE INDEX IF NOT EXISTS catalog_assignment_unique ON catalog.objects(class_id,teacher_id) WHERE kind='assignment';
CREATE INDEX IF NOT EXISTS catalog_directory ON catalog.objects(kind,school_id,id);
CREATE INDEX IF NOT EXISTS catalog_classes ON catalog.objects(term_course_id) WHERE kind='class';
CREATE INDEX IF NOT EXISTS catalog_teacher_classes ON catalog.objects(teacher_id,class_id) WHERE kind='assignment';
-- Persistent directory evidence is independent of teacher source records. A
-- failed website refresh cannot remove teaching facts or the last complete set.
CREATE TABLE IF NOT EXISTS catalog.teacher_directory (
 teacher_id text PRIMARY KEY REFERENCES catalog.objects(id), school_id text NOT NULL,
 teaching boolean NOT NULL DEFAULT false, official boolean NOT NULL DEFAULT false,
 matched_name text NOT NULL DEFAULT '', matched_department_id text NOT NULL DEFAULT '', homepage_url text NOT NULL DEFAULT '',
 teaching_updated_at timestamptz, official_updated_at timestamptz, updated_at timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS catalog_teacher_directory_school ON catalog.teacher_directory(school_id,teacher_id) WHERE teaching OR official;
ALTER TABLE catalog.teacher_directory ADD COLUMN IF NOT EXISTS homepage_site_id text NOT NULL DEFAULT '';
ALTER TABLE catalog.teacher_directory ADD COLUMN IF NOT EXISTS homepage_manual boolean NOT NULL DEFAULT false;
ALTER TABLE catalog.teacher_directory ADD COLUMN IF NOT EXISTS verified_homepage boolean NOT NULL DEFAULT false;
ALTER TABLE catalog.teacher_directory ADD COLUMN IF NOT EXISTS verified_homepage_at timestamptz;
CREATE INDEX IF NOT EXISTS catalog_teacher_directory_homepage ON catalog.teacher_directory(school_id,homepage_site_id) WHERE homepage_site_id<>'' AND official;
CREATE TABLE IF NOT EXISTS catalog.teacher_site_sources (
 school_id text PRIMARY KEY REFERENCES catalog.objects(id), source_id text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0), digest text NOT NULL, observed_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
-- The one-time text restore has its own receipt; the source revision remains the observation.
ALTER TABLE catalog.teacher_site_sources ADD COLUMN IF NOT EXISTS legacy_text_receipt jsonb;
CREATE TABLE IF NOT EXISTS catalog.history(id text NOT NULL, revision bigint NOT NULL, data jsonb NOT NULL, PRIMARY KEY(id,revision));
CREATE TABLE IF NOT EXISTS catalog.enrollments (
 id text PRIMARY KEY, subject text NOT NULL, school_id text NOT NULL, course_id text NOT NULL,
 term_id text NOT NULL, active boolean NOT NULL, data jsonb NOT NULL
);
CREATE INDEX IF NOT EXISTS catalog_enrollment_owner ON catalog.enrollments(subject,school_id,course_id,id) WHERE active;
CREATE TABLE IF NOT EXISTS catalog.replays(key text PRIMARY KEY, data jsonb NOT NULL, expires_at timestamptz);
ALTER TABLE catalog.replays ADD COLUMN IF NOT EXISTS expires_at timestamptz;
CREATE INDEX IF NOT EXISTS catalog_replays_expiry ON catalog.replays(expires_at,key) WHERE expires_at IS NOT NULL;
CREATE OR REPLACE FUNCTION catalog.delete_own_enrollment_replay(p_material text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE fields jsonb;
BEGIN
 IF p_material IS NULL OR octet_length(p_material)>20000 THEN RETURN; END IF;
 fields:=p_material::jsonb;
 IF jsonb_typeof(fields) IS DISTINCT FROM 'array' THEN RETURN; END IF;
 IF jsonb_array_length(fields)<>4 OR fields->>0 IS DISTINCT FROM 'own-source'
  OR jsonb_typeof(fields->1) IS DISTINCT FROM 'string'
  OR jsonb_typeof(fields->2) IS DISTINCT FROM 'string'
  OR jsonb_typeof(fields->3) IS DISTINCT FROM 'string' THEN RETURN; END IF;
 DELETE FROM catalog.replays WHERE key=encode(sha256(convert_to(p_material,'UTF8')),'hex');
END $$;
REVOKE ALL ON FUNCTION catalog.delete_own_enrollment_replay(text) FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.audit(
 id text PRIMARY KEY, data jsonb NOT NULL,
 reason text NOT NULL DEFAULT '', result text NOT NULL DEFAULT 'unknown' CHECK(result IN ('success','denied','failed','unknown')),
 recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),
 audit_actor text NOT NULL DEFAULT 'unknown',audit_target text NOT NULL DEFAULT 'unknown',audit_action text NOT NULL DEFAULT 'unknown',
 audit_school text NOT NULL DEFAULT '*',audit_group text NOT NULL DEFAULT '*',audit_time timestamptz NOT NULL DEFAULT now()
);
-- Old course-identity and maintenance receipts both carried an Until value.
-- Only the three expiring business operations may be backfilled.
UPDATE catalog.replays r SET expires_at=(r.data->>'Until')::timestamptz
 FROM catalog.audit a WHERE a.id=r.key AND a.audit_action IN ('catalog.corrected.v1','catalog.merged.v1','catalog.state_changed.v1')
 AND r.expires_at IS NULL AND r.data->>'Until' IS NOT NULL;

CREATE TABLE IF NOT EXISTS catalog.outbox(id text PRIMARY KEY, data jsonb NOT NULL, sent_at timestamptz);
REVOKE ALL ON SCHEMA catalog FROM PUBLIC;
REVOKE ALL ON ALL TABLES IN SCHEMA catalog FROM PUBLIC;

CREATE TABLE IF NOT EXISTS catalog.redirects(alias_id text PRIMARY KEY REFERENCES catalog.objects(id),canonical_id text NOT NULL REFERENCES catalog.objects(id),reason text NOT NULL,created_at timestamptz NOT NULL);
CREATE INDEX IF NOT EXISTS catalog_redirect_targets ON catalog.redirects(canonical_id,alias_id);
CREATE OR REPLACE FUNCTION catalog.canonical(value text) RETURNS text LANGUAGE sql STABLE AS $$ SELECT COALESCE((SELECT canonical_id FROM catalog.redirects WHERE alias_id=value),value) $$;
CREATE OR REPLACE FUNCTION catalog.public_object(value jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT value || jsonb_build_object('course_id',catalog.canonical(COALESCE(value->>'course_id','')),'teacher_id',catalog.canonical(COALESCE(value->>'teacher_id','')),'term_course_id',catalog.canonical(COALESCE(value->>'term_course_id','')),'class_id',catalog.canonical(COALESCE(value->>'class_id','')))
$$;
REVOKE ALL ON TABLE catalog.redirects FROM PUBLIC;
-- Invoker rights preserve each caller's table permissions.

-- Name lookup also serves historical enrollment records after qualification expiry.
CREATE INDEX IF NOT EXISTS catalog_enrollment_history_owner ON catalog.enrollments(subject,id);

CREATE INDEX IF NOT EXISTS catalog_schedule_class ON catalog.objects(class_id,school_id,id) WHERE kind='schedule';

CREATE TABLE IF NOT EXISTS catalog.timetables(school_id text NOT NULL REFERENCES catalog.objects(id),term_id text NOT NULL REFERENCES catalog.objects(id),data jsonb NOT NULL,PRIMARY KEY(school_id,term_id));
REVOKE ALL ON TABLE catalog.timetables FROM PUBLIC;
CREATE INDEX IF NOT EXISTS catalog_outbox_pending ON catalog.outbox((data->>'source') COLLATE "C",(data->>'subject') COLLATE "C",((data->'data'->>'revision')::bigint),id COLLATE "C") WHERE sent_at IS NULL;
CREATE INDEX IF NOT EXISTS catalog_outbox_sent ON catalog.outbox(sent_at,id) WHERE sent_at IS NOT NULL;

CREATE TABLE IF NOT EXISTS catalog.audit_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 0);
INSERT INTO catalog.audit_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION catalog.audit_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.audit_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
REVOKE ALL ON FUNCTION catalog.audit_invalidate() FROM PUBLIC;
CREATE OR REPLACE TRIGGER audit_invalidate AFTER UPDATE OR DELETE OR TRUNCATE ON catalog.audit FOR EACH STATEMENT EXECUTE FUNCTION catalog.audit_invalidate();
CREATE INDEX IF NOT EXISTS catalog_audit_query ON catalog.audit(audit_time DESC,id COLLATE "C" DESC);
CREATE TABLE IF NOT EXISTS catalog.discovery_history(id text NOT NULL,revision bigint NOT NULL,data jsonb NOT NULL,recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),PRIMARY KEY(id,revision));
CREATE TABLE IF NOT EXISTS catalog.discovery_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 0);
INSERT INTO catalog.discovery_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION catalog.discovery_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.discovery_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
REVOKE ALL ON FUNCTION catalog.discovery_invalidate() FROM PUBLIC;
CREATE OR REPLACE TRIGGER discovery_invalidate AFTER UPDATE OR DELETE OR TRUNCATE ON catalog.discovery_history FOR EACH STATEMENT EXECUTE FUNCTION catalog.discovery_invalidate();
REVOKE ALL ON TABLE catalog.audit_retention,catalog.discovery_history,catalog.discovery_retention FROM PUBLIC;
CREATE INDEX IF NOT EXISTS catalog_discovery_order ON catalog.discovery_history(id COLLATE "C",revision DESC);
CREATE INDEX IF NOT EXISTS catalog_audit_school_order ON catalog.audit(audit_school,audit_time DESC,id COLLATE "C" DESC);

-- Provider-owned daily aggregates and immutable versions used by rebuild cursors.
CREATE TABLE IF NOT EXISTS catalog.activity_buckets(id text PRIMARY KEY,kind text NOT NULL CHECK(kind IN('course','teacher')),target_id text NOT NULL,school_id text NOT NULL,day date NOT NULL,first_count bigint NOT NULL,second_count bigint NOT NULL,revision bigint NOT NULL CHECK(revision>0),visible boolean NOT NULL,data jsonb NOT NULL DEFAULT '{}',UNIQUE(kind,target_id,day));
CREATE INDEX IF NOT EXISTS catalog_activity_target ON catalog.activity_buckets(kind,target_id,day);
CREATE TABLE IF NOT EXISTS catalog.activity_history(id text NOT NULL,revision bigint NOT NULL,day date NOT NULL,data jsonb NOT NULL,recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),PRIMARY KEY(id,revision));
CREATE INDEX IF NOT EXISTS catalog_activity_history_page ON catalog.activity_history(id COLLATE "C",revision DESC);
CREATE INDEX IF NOT EXISTS catalog_activity_history_day ON catalog.activity_history(day,id,revision);
CREATE TABLE IF NOT EXISTS catalog.activity_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 0);
INSERT INTO catalog.activity_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION catalog.invalidate_activity() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.activity_retention SET revision=revision+1 WHERE singleton;RETURN NULL;END $$;
REVOKE ALL ON FUNCTION catalog.invalidate_activity() FROM PUBLIC;
CREATE OR REPLACE TRIGGER invalidate_activity AFTER UPDATE OR DELETE ON catalog.activity_history FOR EACH ROW EXECUTE FUNCTION catalog.invalidate_activity();
CREATE OR REPLACE TRIGGER truncate_activity AFTER TRUNCATE ON catalog.activity_history FOR EACH STATEMENT EXECUTE FUNCTION catalog.invalidate_activity();
REVOKE ALL ON TABLE catalog.activity_buckets,catalog.activity_history,catalog.activity_retention FROM PUBLIC;

-- No account or object identifiers are retained in the deduplication table.
CREATE TABLE IF NOT EXISTS catalog.view_dedup(digest text NOT NULL CHECK(length(digest)=64),day date NOT NULL,PRIMARY KEY(digest,day));
CREATE INDEX IF NOT EXISTS catalog_view_dedup_expiry ON catalog.view_dedup(day,digest);
REVOKE ALL ON catalog.view_dedup FROM PUBLIC;

CREATE TABLE IF NOT EXISTS catalog.view_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),before_day date NOT NULL DEFAULT '0001-01-01');
INSERT INTO catalog.view_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
ALTER TABLE catalog.view_retention ADD COLUMN IF NOT EXISTS legacy_until_day date NOT NULL DEFAULT ((CURRENT_TIMESTAMP AT TIME ZONE 'UTC')::date);
REVOKE ALL ON catalog.view_retention FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.view_day_keys(day date PRIMARY KEY,key bytea NOT NULL CHECK(octet_length(key)=32));
REVOKE ALL ON catalog.view_day_keys FROM PUBLIC;

-- Classification candidates include inherited offering/class values. Keep the
-- selector before school so trusted internal cross-school reads also use it.
CREATE INDEX IF NOT EXISTS catalog_department_filter ON catalog.objects(kind,department_id,school_id,id) INCLUDE(course_id,term_course_id) WHERE department_id<>'';
CREATE INDEX IF NOT EXISTS catalog_category_filter ON catalog.objects(kind,category_id,school_id,id) INCLUDE(course_id,term_course_id) WHERE category_id<>'';
CREATE INDEX IF NOT EXISTS catalog_nature_filter ON catalog.objects(kind,nature_id,school_id,id) INCLUDE(course_id,term_course_id) WHERE nature_id<>'';

-- Chinese names commonly use one/two-character searches, for which pg_trgm
-- cannot extract a trigram. Built-in GIN array_ops supports those searches
-- without extension privileges. Tokens are only a candidate filter; List
-- rechecks the literal substring independently in name, code and each alias.
CREATE OR REPLACE FUNCTION catalog.search_tokens(value jsonb) RETURNS text[]
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT COALESCE(array_agg(DISTINCT token),'{}'::text[]) FROM (
  SELECT substring(v FROM p FOR n) AS token
  FROM (
   SELECT lower(COALESCE(value->>'name','')) AS v
   UNION ALL SELECT lower(COALESCE(value->>'code',''))
   UNION ALL SELECT lower(a) FROM jsonb_array_elements_text(COALESCE(NULLIF(value->'aliases','null'::jsonb),'[]'::jsonb)) a
  ) values_to_index
  CROSS JOIN generate_series(1,2) n
  CROSS JOIN LATERAL generate_series(1,length(v)-n+1) p
 ) tokens
$$;
CREATE INDEX IF NOT EXISTS catalog_name_tokens ON catalog.objects USING gin(catalog.search_tokens(data->'object')) WHERE kind IN ('course','teacher');
-- Keep each directory's posting lists separate: a teacher-name query must not
-- fetch thousands of course rows that share the same short Chinese token.
CREATE INDEX IF NOT EXISTS catalog_course_name_tokens ON catalog.objects USING gin(catalog.search_tokens(data->'object')) WHERE kind='course';
CREATE INDEX IF NOT EXISTS catalog_teacher_name_tokens ON catalog.objects USING gin(catalog.search_tokens(data->'object')) WHERE kind='teacher';

-- Cover the class-to-offering candidate join without reading JSON heap rows.
CREATE INDEX IF NOT EXISTS catalog_offering_course_lookup ON catalog.objects(id) INCLUDE(course_id) WHERE kind='term_course';
CREATE INDEX IF NOT EXISTS catalog_class_offering_lookup ON catalog.objects(id) INCLUDE(term_course_id,department_id,category_id,nature_id) WHERE kind='class';
CREATE INDEX IF NOT EXISTS catalog_class_directory_lookup ON catalog.objects(term_course_id) INCLUDE(department_id,category_id,nature_id) WHERE kind='class';
CREATE INDEX IF NOT EXISTS catalog_offering_directory_lookup ON catalog.objects(course_id) INCLUDE(id,department_id,category_id,nature_id) WHERE kind='term_course';

-- Facets scan bounded classification columns, not the JSON payload of every
-- class/offering. Existing list/search indexes remain unchanged.
CREATE INDEX IF NOT EXISTS catalog_active_directory ON catalog.objects(kind,school_id,id) INCLUDE(name,department_id,category_id,nature_id)
 WHERE kind IN ('course','teacher') AND NOT COALESCE((data->'object'->>'inactive')::boolean,false);
CREATE INDEX IF NOT EXISTS catalog_directory_offering_facets ON catalog.objects(school_id,course_id,id) INCLUDE(department_id,category_id,nature_id)
 WHERE kind='term_course' AND NOT COALESCE((data->'object'->>'inactive')::boolean,false);
CREATE INDEX IF NOT EXISTS catalog_directory_class_facets ON catalog.objects(school_id,term_course_id,id) INCLUDE(department_id,category_id,nature_id)
 WHERE kind='class' AND NOT COALESCE((data->'object'->>'inactive')::boolean,false);
CREATE INDEX IF NOT EXISTS catalog_activity_window ON catalog.activity_buckets(school_id,kind,day,target_id) INCLUDE(first_count) WHERE visible;

-- Changes invalidate cached membership in the same transaction as the object,
-- alias or T2 visibility update. Runtime code only reads this generation.
CREATE TABLE IF NOT EXISTS catalog.directory_revision(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 1);
INSERT INTO catalog.directory_revision(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE OR REPLACE FUNCTION catalog.invalidate_directory() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN UPDATE catalog.directory_revision SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
REVOKE ALL ON FUNCTION catalog.invalidate_directory() FROM PUBLIC;
CREATE OR REPLACE TRIGGER invalidate_directory AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog.objects FOR EACH STATEMENT EXECUTE FUNCTION catalog.invalidate_directory();
CREATE OR REPLACE TRIGGER invalidate_directory AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog.redirects FOR EACH STATEMENT EXECUTE FUNCTION catalog.invalidate_directory();
CREATE OR REPLACE TRIGGER invalidate_directory AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON catalog.teacher_directory FOR EACH STATEMENT EXECUTE FUNCTION catalog.invalidate_directory();
REVOKE ALL ON TABLE catalog.directory_revision FROM PUBLIC;

-- Teacher refresh control and sanitized review data belong to catalog. One
-- active job across all schools fences timers, manual requests and workers.
CREATE TABLE IF NOT EXISTS catalog.teacher_refresh_runs (
 id text PRIMARY KEY, school_id text NOT NULL, status text NOT NULL CHECK(status IN ('queued','running','succeeded','failed','timed_out')),
 requested_at timestamptz NOT NULL, data jsonb NOT NULL
);
ALTER TABLE catalog.teacher_refresh_runs ADD COLUMN IF NOT EXISTS position bigint GENERATED ALWAYS AS IDENTITY;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_teacher_refresh_active ON catalog.teacher_refresh_runs((true)) WHERE status IN ('queued','running');
CREATE INDEX IF NOT EXISTS catalog_teacher_refresh_latest ON catalog.teacher_refresh_runs(school_id,requested_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_refresh_position ON catalog.teacher_refresh_runs(school_id,position DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_refresh_prune ON catalog.teacher_refresh_runs(requested_at,id) WHERE status IN ('succeeded','failed','timed_out');
CREATE TABLE IF NOT EXISTS catalog.teacher_refresh_schedules (
 school_id text PRIMARY KEY, revision bigint NOT NULL CHECK (revision>0), updated_at timestamptz NOT NULL,
 policy jsonb NOT NULL CHECK (jsonb_typeof(policy)='object')
);
CREATE TABLE IF NOT EXISTS catalog.teacher_unmatched_snapshots (
 school_id text PRIMARY KEY, revision bigint NOT NULL, observed_at timestamptz NOT NULL, digest text NOT NULL
);
CREATE TABLE IF NOT EXISTS catalog.teacher_unmatched_sites (
 school_id text NOT NULL, site_id text NOT NULL, reason text NOT NULL, data jsonb NOT NULL,
 PRIMARY KEY(school_id,site_id)
);
CREATE INDEX IF NOT EXISTS catalog_teacher_unmatched_reason ON catalog.teacher_unmatched_sites(school_id,reason,site_id);
-- Current site contents are replaced by complete snapshots. Decisions survive site
-- removal and hold only the stable key, the action and a short last-seen summary.
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_sites (
 school_id text NOT NULL REFERENCES catalog.objects(id), site_id text NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 name text NOT NULL, unit text NOT NULL, url text NOT NULL, reason text NOT NULL,
 candidate_ids text[] NOT NULL, candidate_count bigint NOT NULL CHECK(candidate_count>=cardinality(candidate_ids)),
 profile jsonb NOT NULL, photo_id text NOT NULL DEFAULT '',
 auto_teacher_id text NOT NULL DEFAULT '', auto_name text NOT NULL DEFAULT '', auto_department_id text NOT NULL DEFAULT '',
 PRIMARY KEY(school_id,site_id), UNIQUE(school_id,url) DEFERRABLE INITIALLY DEFERRED
);
ALTER TABLE catalog.teacher_homepage_sites ADD COLUMN IF NOT EXISTS partial_base jsonb;
ALTER TABLE catalog.teacher_homepage_sites ADD COLUMN IF NOT EXISTS partial_digest text NOT NULL DEFAULT '';
ALTER TABLE catalog.teacher_homepage_sites ADD COLUMN IF NOT EXISTS partial_dates jsonb NOT NULL DEFAULT '{}';
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_photos (
 school_id text NOT NULL, site_id text NOT NULL, photo_id text NOT NULL,
 media_type text NOT NULL CHECK(media_type IN ('image/jpeg','image/png')),
 width integer NOT NULL CHECK(width>0), height integer NOT NULL CHECK(height>0),
 data bytea CHECK(octet_length(data) BETWEEN 1 AND 2097152),
 PRIMARY KEY(school_id,site_id,photo_id),
 FOREIGN KEY(school_id,site_id) REFERENCES catalog.teacher_homepage_sites(school_id,site_id) ON DELETE CASCADE
);
ALTER TABLE catalog.teacher_homepage_photos ALTER COLUMN data DROP NOT NULL;
ALTER TABLE catalog.teacher_homepage_sites ADD COLUMN IF NOT EXISTS body_media jsonb NOT NULL DEFAULT '[]'::jsonb
 CHECK(jsonb_typeof(body_media)='array');
-- Body images have a site-wide budget and share bytes by digest. Current site
-- references select which of these private blobs may be served for a teacher.
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_body_images (
 image_id text PRIMARY KEY CHECK(image_id ~ '^[0-9a-f]{64}$'),
 media_type text NOT NULL CONSTRAINT teacher_body_image_allowed_type CHECK(media_type IN ('image/jpeg','image/png','image/gif')),
 width integer NOT NULL CHECK(width BETWEEN 1 AND 8192), height integer NOT NULL CHECK(height BETWEEN 1 AND 8192),
 size_bytes integer NOT NULL CHECK(size_bytes BETWEEN 1 AND 20971520),
 data bytea CHECK(octet_length(data)=size_bytes),
 CHECK(width::bigint*height<=16777216)
);
ALTER TABLE catalog.teacher_homepage_body_images ALTER COLUMN data DROP NOT NULL;
-- Upgrade the original two-type constraint once, including populated tables.
DO $$ BEGIN
 IF EXISTS (SELECT FROM pg_constraint WHERE conrelid='catalog.teacher_homepage_body_images'::regclass
            AND conname='teacher_homepage_body_images_media_type_check') THEN
  ALTER TABLE catalog.teacher_homepage_body_images DROP CONSTRAINT teacher_homepage_body_images_media_type_check,
   ADD CONSTRAINT teacher_body_image_allowed_type CHECK(media_type IN ('image/jpeg','image/png','image/gif'));
 END IF;
END $$;
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_body_refs (
 school_id text NOT NULL, site_id text NOT NULL,
 image_id text NOT NULL REFERENCES catalog.teacher_homepage_body_images(image_id),
 source_url text NOT NULL,
 PRIMARY KEY(school_id,site_id,image_id),
 FOREIGN KEY(school_id,site_id) REFERENCES catalog.teacher_homepage_sites(school_id,site_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_body_refs_image ON catalog.teacher_homepage_body_refs(image_id);
REVOKE ALL ON TABLE catalog.teacher_homepage_body_images,catalog.teacher_homepage_body_refs FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_teachers (
 school_id text NOT NULL REFERENCES catalog.objects(id), teacher_id text NOT NULL REFERENCES catalog.objects(id),
 reason text NOT NULL, candidate_ids text[] NOT NULL,
 candidate_count bigint NOT NULL CHECK(candidate_count>=cardinality(candidate_ids)),
 PRIMARY KEY(school_id,teacher_id)
);
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_decisions (
 school_id text NOT NULL REFERENCES catalog.objects(id), site_id text NOT NULL,
 revision bigint NOT NULL CHECK(revision>0), action text NOT NULL CHECK(action IN ('bind','reject','revoke')),
 teacher_id text NOT NULL DEFAULT '', name text NOT NULL, unit text NOT NULL, updated_at timestamptz NOT NULL,
 PRIMARY KEY(school_id,site_id), CHECK((action='bind')=(teacher_id<>''))
);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_teacher_homepage_decision_teacher
 ON catalog.teacher_homepage_decisions(school_id,teacher_id) WHERE action='bind';
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_review_state (
 school_id text PRIMARY KEY REFERENCES catalog.objects(id), revision bigint NOT NULL CHECK(revision>0)
);
-- Publication controls follow the directory teacher independently of the
-- current match and are never replaced by a website snapshot.
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_controls (
 school_id text NOT NULL REFERENCES catalog.objects(id), teacher_id text NOT NULL REFERENCES catalog.objects(id),
 revision bigint NOT NULL CHECK(revision>0),
 page_visibility text NOT NULL CHECK(page_visibility IN ('visible','hidden','stopped')),
 rules jsonb NOT NULL CHECK(jsonb_typeof(rules)='array'), updated_at timestamptz NOT NULL,
 PRIMARY KEY(school_id,teacher_id)
);
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_allowlists (
 school_id text PRIMARY KEY REFERENCES catalog.objects(id), revision bigint NOT NULL CHECK(revision>0),
 fields jsonb NOT NULL CHECK(jsonb_typeof(fields)='array'), updated_at timestamptz NOT NULL
);
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_override_photos (
 school_id text NOT NULL, teacher_id text NOT NULL, photo_id text NOT NULL CHECK(photo_id ~ '^[0-9a-f]{64}$'),
 media_type text NOT NULL CHECK(media_type IN ('image/jpeg','image/png')),
 width integer NOT NULL CHECK(width BETWEEN 1 AND 4096), height integer NOT NULL CHECK(height BETWEEN 1 AND 4096),
 data bytea CHECK(octet_length(data) BETWEEN 1 AND 2097152),
 PRIMARY KEY(school_id,teacher_id), CHECK(width*height<=8388608),
 FOREIGN KEY(school_id,teacher_id) REFERENCES catalog.teacher_homepage_controls(school_id,teacher_id) DEFERRABLE INITIALLY DEFERRED
);
ALTER TABLE catalog.teacher_homepage_override_photos ALTER COLUMN data DROP NOT NULL;
REVOKE ALL ON TABLE catalog.teacher_homepage_sites,catalog.teacher_homepage_photos,catalog.teacher_homepage_teachers,
 catalog.teacher_homepage_decisions,catalog.teacher_homepage_review_state,catalog.teacher_homepage_controls,
 catalog.teacher_homepage_allowlists,catalog.teacher_homepage_override_photos FROM PUBLIC;
-- Versioned public directory. Source objects and private enrollments remain owned
-- by their existing tables. A head is published only after every projection passes.
CREATE TABLE IF NOT EXISTS catalog.term_orders (
 school_id text NOT NULL, id text PRIMARY KEY, sort_key integer NOT NULL,
 data jsonb NOT NULL, CHECK(sort_key=0 OR sort_key BETWEEN 19001 AND 22003)
);
CREATE TABLE IF NOT EXISTS catalog.projection_generations (
 version bigint PRIMARY KEY, school_id text NOT NULL, policy jsonb NOT NULL,
 source_revision bigint NOT NULL, built_at timestamptz NOT NULL, report jsonb NOT NULL DEFAULT '{}'
);
CREATE TABLE IF NOT EXISTS catalog.projection_heads (
 school_id text PRIMARY KEY, version bigint NOT NULL, policy jsonb NOT NULL
);
CREATE TABLE IF NOT EXISTS catalog.projection_failures (
 school_id text PRIMARY KEY, failed_at timestamptz NOT NULL, reason text NOT NULL
);
CREATE TABLE IF NOT EXISTS catalog.projection_pending (
 school_id text PRIMARY KEY, requested_at timestamptz NOT NULL, updated_at timestamptz NOT NULL
);
ALTER TABLE catalog.projection_pending ADD COLUMN IF NOT EXISTS homepage_revoked_ids text[] NOT NULL DEFAULT '{}';
ALTER TABLE catalog.projection_pending ADD COLUMN IF NOT EXISTS verified_teachers_unavailable_ids text[] NOT NULL DEFAULT '{}';
CREATE TABLE IF NOT EXISTS catalog.projection_rebuild_runs (
 id text PRIMARY KEY, school_id text NOT NULL,
 status text NOT NULL CHECK(status IN ('queued','running','succeeded','failed','timed_out')),
 requested_at timestamptz NOT NULL, policy_digest text NOT NULL, data jsonb NOT NULL
);
ALTER TABLE catalog.projection_rebuild_runs ADD COLUMN IF NOT EXISTS position bigint GENERATED ALWAYS AS IDENTITY;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_projection_rebuild_active ON catalog.projection_rebuild_runs(school_id) WHERE status IN ('queued','running');
CREATE INDEX IF NOT EXISTS catalog_projection_rebuild_position ON catalog.projection_rebuild_runs(school_id,position DESC);
REVOKE ALL ON TABLE catalog.projection_pending,catalog.projection_rebuild_runs FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.projection_imports (
 school_id text PRIMARY KEY, batch text NOT NULL, state text NOT NULL CHECK(state IN('running','failed','complete')),
 started_at timestamptz NOT NULL, updated_at timestamptz NOT NULL, deadline timestamptz NOT NULL
);
ALTER TABLE catalog.projection_imports ADD COLUMN IF NOT EXISTS attempt_id text NOT NULL DEFAULT '';
CREATE TABLE IF NOT EXISTS catalog.projection_objects (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 id text NOT NULL, school_id text NOT NULL, kind text NOT NULL, name text NOT NULL,
 department_id text NOT NULL DEFAULT '', category_id text NOT NULL DEFAULT '', nature_id text NOT NULL DEFAULT '',
 course_id text NOT NULL DEFAULT '', term_id text NOT NULL DEFAULT '', term_course_id text NOT NULL DEFAULT '',
 class_id text NOT NULL DEFAULT '', teacher_id text NOT NULL DEFAULT '',
 term_key integer NOT NULL DEFAULT 0, visible boolean NOT NULL DEFAULT false,
 teaching boolean NOT NULL DEFAULT false, official boolean NOT NULL DEFAULT false, data jsonb NOT NULL,
 PRIMARY KEY(version,id)
);
ALTER TABLE catalog.projection_objects ADD COLUMN IF NOT EXISTS verified_homepage boolean NOT NULL DEFAULT false;
ALTER TABLE catalog.projection_objects ADD COLUMN IF NOT EXISTS category_remapped boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS projection_objects_page ON catalog.projection_objects(version,kind,id) WHERE visible;
CREATE INDEX IF NOT EXISTS projection_objects_terms ON catalog.projection_objects(version,kind,term_key DESC,id) WHERE visible;
CREATE INDEX IF NOT EXISTS projection_objects_course ON catalog.projection_objects(version,course_id,kind,id);
CREATE INDEX IF NOT EXISTS projection_objects_class ON catalog.projection_objects(version,class_id,kind,id);
CREATE INDEX IF NOT EXISTS projection_objects_offering ON catalog.projection_objects(version,term_course_id,kind,id);
CREATE INDEX IF NOT EXISTS projection_objects_teacher ON catalog.projection_objects(version,teacher_id,kind,id);
-- Source-to-project membership is versioned with the public directory. Unknown
-- classes retain a reason for aggregate diagnostics and never receive a target.
CREATE TABLE IF NOT EXISTS catalog.projection_sports_sources (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 course_id text NOT NULL, PRIMARY KEY(version,course_id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_sports_classes (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 class_id text NOT NULL, source_course_id text NOT NULL, term_id text NOT NULL,
 project_id text NOT NULL, offering_id text NOT NULL, reason text NOT NULL,
 PRIMARY KEY(version,class_id), CHECK(reason IN('','missing_project_code','unknown_project_code','missing_teacher'))
);
CREATE INDEX IF NOT EXISTS projection_sports_project ON catalog.projection_sports_classes(version,project_id,class_id) WHERE reason='';
REVOKE ALL ON catalog.projection_sports_sources,catalog.projection_sports_classes FROM PUBLIC;
CREATE TABLE IF NOT EXISTS catalog.projection_variants (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 course_id text NOT NULL, offering_id text NOT NULL, class_id text NOT NULL, term_id text NOT NULL,
 term_key integer NOT NULL, department_id text NOT NULL, category_id text NOT NULL, nature_id text NOT NULL,
 teacher_ids text[] NOT NULL DEFAULT '{}', PRIMARY KEY(version,course_id,offering_id,class_id)
);
CREATE INDEX IF NOT EXISTS projection_variants_department ON catalog.projection_variants(version,department_id,course_id);
CREATE INDEX IF NOT EXISTS projection_variants_category ON catalog.projection_variants(version,category_id,course_id);
CREATE INDEX IF NOT EXISTS projection_variants_nature ON catalog.projection_variants(version,nature_id,course_id);
CREATE INDEX IF NOT EXISTS projection_variants_teachers ON catalog.projection_variants USING gin(teacher_ids);
CREATE TABLE IF NOT EXISTS catalog.projection_relations (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 course_id text NOT NULL, teacher_id text NOT NULL, term_id text NOT NULL, offering_id text NOT NULL,
 PRIMARY KEY(version,course_id,teacher_id,term_id,offering_id)
);
CREATE INDEX IF NOT EXISTS projection_relations_teacher ON catalog.projection_relations(version,teacher_id,course_id);
CREATE TABLE IF NOT EXISTS catalog.projection_teaching_history (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 teacher_id text NOT NULL,course_id text NOT NULL,PRIMARY KEY(version,teacher_id,course_id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_options (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 owner_kind text NOT NULL, kind text NOT NULL, id text NOT NULL, name text NOT NULL,
 count bigint NOT NULL CHECK(count>0), term_key integer NOT NULL DEFAULT 0,
 PRIMARY KEY(version,owner_kind,kind,id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_aliases (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 alias_id text NOT NULL, canonical_id text NOT NULL, PRIMARY KEY(version,alias_id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_summaries (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 id text NOT NULL, data jsonb NOT NULL, PRIMARY KEY(version,id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_documents (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 id text NOT NULL, data jsonb NOT NULL, PRIMARY KEY(version,id)
);
CREATE TABLE IF NOT EXISTS catalog.projection_selections (
 version bigint NOT NULL REFERENCES catalog.projection_generations(version) ON DELETE CASCADE,
 kind text NOT NULL CHECK(kind IN('course','teacher')),data jsonb NOT NULL,
 PRIMARY KEY(version,kind),CHECK(jsonb_typeof(data)='object')
);
-- Fixed owner function for fresh-generation planner statistics. No source
-- tables or arbitrary SQL are accessible through this maintenance capability.
CREATE OR REPLACE FUNCTION catalog.analyze_directory_projection() RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN
 ANALYZE catalog.projection_objects;
 ANALYZE catalog.projection_sports_sources;
 ANALYZE catalog.projection_sports_classes;
 ANALYZE catalog.projection_variants;
 ANALYZE catalog.projection_relations;
 ANALYZE catalog.projection_options;
 ANALYZE catalog.projection_aliases;
 ANALYZE catalog.projection_heads;
 ANALYZE catalog.projection_generations;
 ANALYZE catalog.projection_summaries;
 ANALYZE catalog.projection_documents;
 ANALYZE catalog.projection_selections;
 ANALYZE catalog.projection_teaching_history;
END $$;
REVOKE ALL ON FUNCTION catalog.analyze_directory_projection() FROM PUBLIC;

CREATE TABLE IF NOT EXISTS catalog.teacher_image_signature_limits (
 scope text NOT NULL CHECK(scope IN ('global','user','ip')),
 identity_hash bytea NOT NULL, window_start timestamptz NOT NULL, issued integer NOT NULL CHECK(issued>0),
 PRIMARY KEY(scope,identity_hash)
);
CREATE INDEX IF NOT EXISTS teacher_image_signature_expiry ON catalog.teacher_image_signature_limits(window_start);
REVOKE ALL ON catalog.teacher_image_signature_limits FROM PUBLIC;

CREATE TABLE IF NOT EXISTS catalog.teacher_image_objects (
 class text NOT NULL CHECK(class IN ('avatars','body')), digest text NOT NULL CHECK(digest ~ '^[a-f0-9]{64}$'),
 has_delivery boolean NOT NULL DEFAULT false, copy_pending boolean NOT NULL DEFAULT false, next_check timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(class,digest)
);
CREATE INDEX IF NOT EXISTS teacher_image_objects_check ON catalog.teacher_image_objects(next_check);
CREATE TABLE IF NOT EXISTS catalog.teacher_image_publications (
 class text NOT NULL, digest text NOT NULL, kind text NOT NULL, school text NOT NULL, owner_id text NOT NULL,
 next_check timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(class,digest,kind,school,owner_id),
 FOREIGN KEY (class,digest) REFERENCES catalog.teacher_image_objects ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS teacher_image_publications_check ON catalog.teacher_image_publications(next_check);
CREATE TABLE IF NOT EXISTS catalog.teacher_image_purges (
 class text NOT NULL CHECK(class IN ('avatars','body')), digest text NOT NULL CHECK(digest ~ '^[a-f0-9]{64}$'),
 queued_at timestamptz NOT NULL DEFAULT now(), job_id text NOT NULL DEFAULT '', PRIMARY KEY(class,digest)
);
REVOKE ALL ON catalog.teacher_image_objects,catalog.teacher_image_publications,catalog.teacher_image_purges FROM PUBLIC;
CREATE INDEX IF NOT EXISTS teacher_image_source_digest ON catalog.teacher_homepage_photos(photo_id) WHERE data IS NULL;
CREATE INDEX IF NOT EXISTS teacher_image_override_digest ON catalog.teacher_homepage_override_photos(photo_id) WHERE data IS NULL;
CREATE INDEX IF NOT EXISTS teacher_image_publication_owner ON catalog.teacher_image_publications(school,owner_id);

-- Existing rows first became observable to this retention policy at migration.
-- PostgreSQL stores the stable column default without rewriting the table.
ALTER TABLE catalog.discovery_history ADD COLUMN IF NOT EXISTS retention_at timestamptz NOT NULL DEFAULT statement_timestamp();
ALTER TABLE catalog.discovery_history ADD COLUMN IF NOT EXISTS retention_basis text NOT NULL DEFAULT 'first_observed';
ALTER TABLE catalog.discovery_history ALTER COLUMN retention_basis SET DEFAULT 'recorded_write';
CREATE TABLE IF NOT EXISTS catalog.discovery_scan (
 singleton boolean PRIMARY KEY CHECK(singleton), after_id text COLLATE "C" NOT NULL DEFAULT '', after_revision bigint NOT NULL DEFAULT 0
);
INSERT INTO catalog.discovery_scan(singleton) VALUES(true) ON CONFLICT DO NOTHING;
CREATE INDEX IF NOT EXISTS catalog_projected_object_generations ON catalog.projection_documents(id,version);
CREATE TABLE IF NOT EXISTS catalog.discovery_holds (
 id text NOT NULL, revision bigint NOT NULL, case_ref text NOT NULL, basis text NOT NULL, purpose text NOT NULL, end_condition text NOT NULL,
 review_at timestamptz NOT NULL, until_at timestamptz NOT NULL CHECK(isfinite(until_at) AND review_at<=until_at),
 PRIMARY KEY(id,revision,case_ref), FOREIGN KEY(id,revision) REFERENCES catalog.discovery_history(id,revision) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS catalog.discovery_delivery_evidence(
 id text NOT NULL, revision bigint NOT NULL, delivered_at timestamptz NOT NULL, sealed boolean NOT NULL DEFAULT false,
 next_check timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(id,revision)
);
CREATE INDEX IF NOT EXISTS discovery_proof_retry ON catalog.discovery_delivery_evidence(next_check,id,revision);
CREATE INDEX IF NOT EXISTS discovery_history_scan ON catalog.discovery_history(id COLLATE "C",revision);
CREATE INDEX IF NOT EXISTS discovery_outbox_proof ON catalog.outbox((data->>'subject'),((data#>>'{data,revision}')::bigint),sent_at)
 WHERE data->>'type'='catalog.discovery.v1';
CREATE OR REPLACE FUNCTION catalog.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF NEW.data->>'type'='catalog.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.data#>>'{data,visible}'='false' THEN
   INSERT INTO catalog.discovery_delivery_evidence(id,revision,delivered_at)
   VALUES(NEW.data->>'subject',(NEW.data#>>'{data,revision}')::bigint,NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS capture_discovery_delivery ON catalog.outbox;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON catalog.outbox FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL) EXECUTE FUNCTION catalog.capture_discovery_delivery();

CREATE OR REPLACE FUNCTION catalog.maintain_discovery_history(p_limit integer) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE pos catalog.discovery_scan; item record; successor record; observed timestamptz; observed_basis text; committed timestamptz; n integer:=0;
BEGIN
 IF p_limit IS NULL OR p_limit NOT BETWEEN 1 AND 100 THEN RAISE EXCEPTION 'invalid limit' USING ERRCODE='22023'; END IF;
 SELECT * INTO pos FROM catalog.discovery_scan WHERE singleton FOR UPDATE SKIP LOCKED;
 IF NOT FOUND THEN RETURN; END IF;
 FOR item IN SELECT id,revision,recorded_xid,retention_at,retention_basis,data->>'visible' AS visible
   FROM catalog.discovery_history WHERE (id COLLATE "C",revision)>(pos.after_id,pos.after_revision)
   ORDER BY id COLLATE "C",revision LIMIT p_limit FOR UPDATE
 LOOP
  n:=n+1; pos.after_id:=item.id; pos.after_revision:=item.revision;
  -- Persist available transaction evidence before the server discards old XIDs.
  IF item.retention_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
    AND pg_current_xact_id()::text::numeric-item.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed:=pg_xact_commit_timestamp(item.recorded_xid::xid);
    IF committed IS NOT NULL AND committed<=item.retention_at THEN
      UPDATE catalog.discovery_history SET retention_at=committed,retention_basis='history_commit' WHERE id=item.id AND revision=item.revision;
    END IF;
  END IF;
   IF item.visible='false' THEN
     -- Recover positive delivery evidence still present before this migration.
     INSERT INTO catalog.discovery_delivery_evidence(id,revision,delivered_at)
      SELECT item.id,item.revision,e.sent_at FROM catalog.outbox e WHERE e.data->>'type'='catalog.discovery.v1' AND e.data->>'subject'=item.id
       AND (e.data#>>'{data,revision}')::bigint=item.revision AND e.data#>>'{data,visible}'='false' AND e.sent_at IS NOT NULL
       LIMIT 1 ON CONFLICT DO NOTHING;
   CONTINUE;
   END IF;
  SELECT recorded_xid,retention_at,retention_basis INTO successor FROM catalog.discovery_history
   WHERE id=item.id AND revision>item.revision ORDER BY revision LIMIT 1;
  IF NOT FOUND THEN CONTINUE; END IF;
  observed:=successor.retention_at; observed_basis:=successor.retention_basis;
  IF observed_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
    AND pg_current_xact_id()::text::numeric-successor.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed:=pg_xact_commit_timestamp(successor.recorded_xid::xid);
    IF committed IS NOT NULL THEN observed:=committed; END IF;
  END IF;
  IF observed + interval '90 days' > statement_timestamp() OR EXISTS(
    SELECT 1 FROM catalog.discovery_holds WHERE id=item.id AND revision=item.revision AND until_at>statement_timestamp()) THEN CONTINUE; END IF;
  DELETE FROM catalog.discovery_history WHERE id=item.id AND revision=item.revision;
  DELETE FROM catalog.discovery_delivery_evidence WHERE id=item.id AND revision=item.revision AND NOT sealed;
 END LOOP;
 UPDATE catalog.discovery_scan SET after_id=CASE WHEN n<p_limit THEN '' ELSE pos.after_id END,
  after_revision=CASE WHEN n<p_limit THEN 0 ELSE pos.after_revision END WHERE singleton;
END $$;

-- A terminal revision can be retired only after all prior history and pending
-- deliveries are gone. A positive relay receipt and the Search acknowledgment
-- are separate; absence from the outbox alone cannot authorize a deletion.
CREATE OR REPLACE FUNCTION catalog.seal_discovery_retirement(p_id text,p_revision bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE h catalog.discovery_history; observed timestamptz; committed timestamptz;
BEGIN
 SELECT * INTO h FROM catalog.discovery_history WHERE id=p_id AND revision=p_revision FOR UPDATE;
 IF NOT FOUND THEN RETURN EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision AND sealed); END IF;
 observed:=h.retention_at;
 IF h.retention_basis='first_observed' AND current_setting('track_commit_timestamp')='on'
   AND pg_current_xact_id()::text::numeric-h.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
   committed:=pg_xact_commit_timestamp(h.recorded_xid::xid);
   observed:=COALESCE(committed,observed);
 END IF;
 IF h.data->>'visible' IS DISTINCT FROM 'false' OR observed+interval '90 days'>statement_timestamp()
  OR NOT EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision)
  OR EXISTS(SELECT 1 FROM catalog.discovery_history WHERE id=p_id AND revision<p_revision)
  OR EXISTS(SELECT 1 FROM catalog.outbox WHERE data->>'type'='catalog.discovery.v1' AND data->>'subject'=p_id AND sent_at IS NULL)
  OR EXISTS(SELECT 1 FROM catalog.discovery_holds WHERE id=p_id AND revision=p_revision AND until_at>statement_timestamp())
  OR EXISTS(SELECT 1 FROM catalog.projection_documents WHERE id=p_id) OR EXISTS(SELECT 1 FROM catalog.objects WHERE id=p_id)
  THEN RETURN false; END IF;
 UPDATE catalog.discovery_delivery_evidence SET sealed=true WHERE id=p_id AND revision=p_revision;
 DELETE FROM catalog.discovery_history WHERE id=p_id AND revision=p_revision;
 RETURN true;
END $$;
REVOKE ALL ON FUNCTION catalog.capture_discovery_delivery(), catalog.maintain_discovery_history(integer),catalog.seal_discovery_retirement(text,bigint) FROM PUBLIC;

CREATE OR REPLACE FUNCTION catalog.claim_discovery_retirements(p_limit integer)
RETURNS TABLE(object_id text,object_revision bigint,already_sealed boolean)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH due AS (SELECT id,revision FROM catalog.discovery_delivery_evidence e WHERE next_check<=statement_timestamp() AND NOT EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence older WHERE older.id=e.id AND older.revision<e.revision)
 ORDER BY next_check,id,revision LIMIT least(greatest(p_limit,0),100) FOR UPDATE SKIP LOCKED)
 UPDATE catalog.discovery_delivery_evidence p SET next_check=statement_timestamp()+interval '1 hour' FROM due
 WHERE (p.id,p.revision)=(due.id,due.revision) RETURNING p.id,p.revision,p.sealed
$$;
CREATE OR REPLACE FUNCTION catalog.ack_discovery_retirement(p_id text,p_revision bigint)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 DELETE FROM catalog.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision AND sealed
$$;
REVOKE ALL ON FUNCTION catalog.claim_discovery_retirements(integer),catalog.ack_discovery_retirement(text,bigint) FROM PUBLIC;

CREATE TABLE IF NOT EXISTS catalog.teacher_avatar_cache (
 source_digest text PRIMARY KEY CHECK(source_digest ~ '^[a-f0-9]{64}$'),
 digest text NOT NULL CHECK(digest ~ '^[a-f0-9]{64}$'),
 created_at timestamptz NOT NULL DEFAULT now(),
 data bytea CHECK(data IS NULL OR octet_length(data) BETWEEN 1 AND 32768)
);
CREATE INDEX IF NOT EXISTS teacher_avatar_cache_content ON catalog.teacher_avatar_cache(digest);
CREATE INDEX IF NOT EXISTS teacher_avatar_cache_age ON catalog.teacher_avatar_cache(created_at,source_digest);
REVOKE ALL ON catalog.teacher_avatar_cache FROM PUBLIC;
