-- +goose Up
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
-- +goose StatementBegin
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
-- +goose StatementEnd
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.canonical(value text) RETURNS text LANGUAGE sql STABLE AS $$ SELECT COALESCE((SELECT canonical_id FROM catalog.redirects WHERE alias_id=value),value) $$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.public_object(value jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT value || jsonb_build_object('course_id',catalog.canonical(COALESCE(value->>'course_id','')),'teacher_id',catalog.canonical(COALESCE(value->>'teacher_id','')),'term_course_id',catalog.canonical(COALESCE(value->>'term_course_id','')),'class_id',catalog.canonical(COALESCE(value->>'class_id','')))
$$;
-- +goose StatementEnd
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.audit_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.audit_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.audit_invalidate() FROM PUBLIC;
CREATE OR REPLACE TRIGGER audit_invalidate AFTER UPDATE OR DELETE OR TRUNCATE ON catalog.audit FOR EACH STATEMENT EXECUTE FUNCTION catalog.audit_invalidate();
CREATE INDEX IF NOT EXISTS catalog_audit_query ON catalog.audit(audit_time DESC,id COLLATE "C" DESC);
CREATE TABLE IF NOT EXISTS catalog.discovery_history(id text NOT NULL,revision bigint NOT NULL,data jsonb NOT NULL,recorded_xid xid8 NOT NULL DEFAULT pg_current_xact_id(),PRIMARY KEY(id,revision));
CREATE TABLE IF NOT EXISTS catalog.discovery_retention(singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton),revision bigint NOT NULL DEFAULT 0);
INSERT INTO catalog.discovery_retention(singleton) VALUES(true) ON CONFLICT DO NOTHING;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.discovery_invalidate() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.discovery_retention SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
-- +goose StatementEnd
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.invalidate_activity() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN UPDATE catalog.activity_retention SET revision=revision+1 WHERE singleton;RETURN NULL;END $$;
-- +goose StatementEnd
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
-- +goose StatementBegin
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
-- +goose StatementEnd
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.invalidate_directory() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN UPDATE catalog.directory_revision SET revision=revision+1 WHERE singleton; RETURN NULL; END $$;
-- +goose StatementEnd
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
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS (SELECT FROM pg_constraint WHERE conrelid='catalog.teacher_homepage_body_images'::regclass
            AND conname='teacher_homepage_body_images_media_type_check') THEN
  ALTER TABLE catalog.teacher_homepage_body_images DROP CONSTRAINT teacher_homepage_body_images_media_type_check,
   ADD CONSTRAINT teacher_body_image_allowed_type CHECK(media_type IN ('image/jpeg','image/png','image/gif'));
 END IF;
END $$;
-- +goose StatementEnd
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
-- +goose StatementBegin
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
-- +goose StatementEnd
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
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 IF NEW.data->>'type'='catalog.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.data#>>'{data,visible}'='false' THEN
   INSERT INTO catalog.discovery_delivery_evidence(id,revision,delivered_at)
   VALUES(NEW.data->>'subject',(NEW.data#>>'{data,revision}')::bigint,NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
DROP TRIGGER IF EXISTS capture_discovery_delivery ON catalog.outbox;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON catalog.outbox FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL) EXECUTE FUNCTION catalog.capture_discovery_delivery();

-- +goose StatementBegin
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
-- +goose StatementEnd

-- A terminal revision can be retired only after all prior history and pending
-- deliveries are gone. A positive relay receipt and the Search acknowledgment
-- are separate; absence from the outbox alone cannot authorize a deletion.
-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.capture_discovery_delivery(), catalog.maintain_discovery_history(integer),catalog.seal_discovery_retirement(text,bigint) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.claim_discovery_retirements(p_limit integer)
RETURNS TABLE(object_id text,object_revision bigint,already_sealed boolean)
LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 WITH due AS (SELECT id,revision FROM catalog.discovery_delivery_evidence e WHERE next_check<=statement_timestamp() AND NOT EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence older WHERE older.id=e.id AND older.revision<e.revision)
 ORDER BY next_check,id,revision LIMIT least(greatest(p_limit,0),100) FOR UPDATE SKIP LOCKED)
 UPDATE catalog.discovery_delivery_evidence p SET next_check=statement_timestamp()+interval '1 hour' FROM due
 WHERE (p.id,p.revision)=(due.id,due.revision) RETURNING p.id,p.revision,p.sealed
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.ack_discovery_retirement(p_id text,p_revision bigint)
RETURNS void LANGUAGE sql SECURITY DEFINER SET search_path=pg_catalog AS $$
 DELETE FROM catalog.discovery_delivery_evidence WHERE id=p_id AND revision=p_revision AND sealed
$$;
-- +goose StatementEnd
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
-- Separate functions/indexes preserve rollback compatibility. Existing token
-- indexes are never reused after changing an immutable function's meaning.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.search_values(value jsonb) RETURNS SETOF text
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT COALESCE(value->>'name','')
 UNION ALL SELECT COALESCE(value->>'code','')
 UNION ALL SELECT COALESCE(value->>'english_name','')
 UNION ALL SELECT a FROM jsonb_array_elements_text(
  COALESCE(NULLIF(value->'aliases','null'::jsonb),'[]'::jsonb)
  || COALESCE(NULLIF(value->'former_codes','null'::jsonb),'[]'::jsonb)
  || COALESCE(NULLIF(value->'former_names','null'::jsonb),'[]'::jsonb)) a
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.matches_query(value jsonb,query text) RETURNS boolean
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT EXISTS(SELECT 1 FROM catalog.search_values(value) v WHERE strpos(lower(v),lower(query))>0)
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.search_tokens_v2(value jsonb) RETURNS text[]
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
 SELECT COALESCE(array_agg(DISTINCT token),'{}'::text[]) FROM (
  SELECT substring(lower(v) FROM p FOR n) AS token
  FROM catalog.search_values(value) v
  CROSS JOIN generate_series(1,2) n
  CROSS JOIN LATERAL generate_series(1,length(v)-n+1) p
 ) tokens
$$;
-- +goose StatementEnd
CREATE INDEX IF NOT EXISTS catalog_course_search_v2 ON catalog.objects USING gin(catalog.search_tokens_v2(data->'object')) WHERE kind='course';
CREATE INDEX IF NOT EXISTS catalog_teacher_search_v2 ON catalog.objects USING gin(catalog.search_tokens_v2(data->'object')) WHERE kind='teacher';
-- Two anonymous view totals cover the two Beijing dates intersecting a UTC day.
-- Keeping the overlap counts allows either calendar to be rebuilt after new writes.
CREATE TABLE IF NOT EXISTS catalog.activity_view_segments (
    kind text NOT NULL CHECK (kind IN ('course','teacher')),
    target_id text NOT NULL,
    utc_day date NOT NULL,
    early_views bigint NOT NULL CHECK (early_views >= 0),
    late_views bigint NOT NULL CHECK (late_views >= 0),
    PRIMARY KEY (kind, target_id, utc_day)
);
CREATE TABLE IF NOT EXISTS catalog.activity_calendar (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    beijing boolean NOT NULL DEFAULT false,
    seeded boolean NOT NULL DEFAULT false,
    switching boolean NOT NULL DEFAULT false,
    utc_view_floor date NOT NULL DEFAULT '0001-01-01',
    beijing_view_floor date NOT NULL DEFAULT '0001-01-01'
);
INSERT INTO catalog.activity_calendar(singleton) VALUES (true) ON CONFLICT DO NOTHING;
REVOKE ALL ON catalog.activity_view_segments, catalog.activity_calendar FROM PUBLIC;
-- Generic module-wide runtime grants still apply. With no policies, RLS limits
-- access to the migration owner and the owner's ledger trigger.
ALTER TABLE catalog.activity_view_segments ENABLE ROW LEVEL SECURITY;
ALTER TABLE catalog.activity_calendar ENABLE ROW LEVEL SECURITY;

-- Both executable versions write timestamped full snapshots in the view's
-- transaction. Only call this for actual changes in the canonical calendar.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.capture_view_segment() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    state catalog.activity_calendar%ROWTYPE;
    snapshot jsonb := NEW.data->'data';
    prior_views bigint;
    delta bigint;
    event_at timestamptz;
    event_utc_day date;
    expected_day date;
BEGIN
    SELECT * INTO STRICT state FROM catalog.activity_calendar WHERE singleton;
    IF state.switching THEN
        RETURN NULL;
    END IF;
    IF (NEW.data->>'type') <> (CASE WHEN state.beijing THEN 'discovery.activity.v2' ELSE 'discovery.activity.v1' END) THEN
        RAISE EXCEPTION 'catalog activity event calendar does not match storage';
    END IF;

    IF (snapshot->>'revision')::bigint = 1 THEN
        prior_views := 0;
    ELSE
        SELECT (h.data->'metrics'->>'views')::bigint INTO STRICT prior_views
        FROM catalog.activity_history h
        WHERE h.id = snapshot->>'id' AND h.revision = (snapshot->>'revision')::bigint - 1;
    END IF;
    delta := (snapshot->'metrics'->>'views')::bigint - prior_views;
    IF delta = 0 THEN
        RETURN NULL;
    END IF;

    -- Go emits nanoseconds while PostgreSQL rounds to microseconds. Truncate
    -- before parsing so the last nanosecond stays on its original date.
    event_at := regexp_replace(NEW.data->>'time', '([.][0-9]{6})[0-9]+', '\1')::timestamptz;
    event_utc_day := (event_at AT TIME ZONE 'UTC')::date;
    expected_day := CASE WHEN state.beijing THEN (event_at AT TIME ZONE 'Asia/Shanghai')::date ELSE event_utc_day END;
    IF delta < 0 OR expected_day IS DISTINCT FROM (snapshot->>'day')::date THEN
        RAISE EXCEPTION 'catalog view delta does not match its activity day';
    END IF;

    INSERT INTO catalog.activity_view_segments AS s(kind, target_id, utc_day, early_views, late_views)
    VALUES (snapshot->'target'->>'kind', snapshot->'target'->>'id', event_utc_day,
            CASE WHEN (event_at AT TIME ZONE 'Asia/Shanghai')::date = event_utc_day THEN delta ELSE 0 END,
            CASE WHEN (event_at AT TIME ZONE 'Asia/Shanghai')::date > event_utc_day THEN delta ELSE 0 END)
    ON CONFLICT (kind, target_id, utc_day) DO UPDATE
    SET early_views = s.early_views + EXCLUDED.early_views,
        late_views = s.late_views + EXCLUDED.late_views;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.capture_view_segment() FROM PUBLIC;
CREATE OR REPLACE TRIGGER capture_view_segment AFTER INSERT ON catalog.outbox FOR EACH ROW
WHEN ((NEW.data->>'type') IN ('discovery.activity.v1', 'discovery.activity.v2'))
EXECUTE FUNCTION catalog.capture_view_segment();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.seed_view_segments(cutover_at timestamptz) RETURNS void
LANGUAGE sql SET search_path = pg_catalog AS $$
    WITH events AS MATERIALIZED (
        SELECT data->>'subject' AS id, (data->'data'->>'revision')::bigint AS revision,
               (data->'data'->'metrics'->>'views')::bigint AS views,
               regexp_replace(data->>'time', '([.][0-9]{6})[0-9]+', '\1')::timestamptz AS event_at
        FROM catalog.outbox
        WHERE data->>'type' = 'discovery.activity.v1'
    ), proven AS (
        SELECT b.id, (e.event_at AT TIME ZONE 'Asia/Shanghai')::date > b.day AS late,
               e.views - CASE WHEN e.revision = 1 THEN 0 ELSE COALESCE(
                   (h.data->'metrics'->>'views')::bigint, prev.views,
                   -- Each legacy revision added at most one view.
                   CASE WHEN e.views = e.revision THEN e.views - 1 END) END AS delta
        FROM events e
        JOIN catalog.activity_buckets b ON b.id = e.id AND e.revision <= b.revision
        LEFT JOIN catalog.activity_history h ON h.id = e.id AND h.revision = e.revision - 1
        LEFT JOIN events prev ON prev.id = e.id AND prev.revision = e.revision - 1
        WHERE (e.event_at AT TIME ZONE 'UTC')::date = b.day
    ), known AS (
        SELECT id, COALESCE(sum(delta) FILTER (WHERE late), 0)::bigint AS late_views,
                   COALESCE(sum(delta) FILTER (WHERE NOT late), 0)::bigint AS early_views
        FROM proven WHERE delta > 0
        GROUP BY id
    ), unsplit AS (
        SELECT b.kind, b.target_id, b.day, b.first_count, COALESCE(k.late_views, 0) AS late_views,
               b.first_count - COALESCE(k.late_views, 0) - COALESCE(k.early_views, 0) AS unknown_views,
               GREATEST(0, LEAST(86400, EXTRACT(EPOCH FROM
                   (cutover_at AT TIME ZONE 'UTC') - b.day::timestamp))) AS elapsed_seconds
        FROM catalog.activity_buckets b LEFT JOIN known k USING (id)
        WHERE b.first_count > 0
    ), split AS (
        -- The ongoing UTC day can contribute only from the hours elapsed at cutover.
        SELECT *, late_views + round(unknown_views * GREATEST(elapsed_seconds - 57600, 0)
                                     / GREATEST(elapsed_seconds, 1))::bigint AS assigned_late
        FROM unsplit
    )
    INSERT INTO catalog.activity_view_segments(kind, target_id, utc_day, early_views, late_views)
    SELECT kind, target_id, day,
           CASE WHEN unknown_views >= 0 THEN first_count - assigned_late ELSE -1 END,
           assigned_late
    FROM split
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.seed_view_segments(timestamptz) FROM PUBLIC;

-- Publish complete snapshots with higher revisions, including zero buckets
-- whose views moved to another date. Older history remains available until its
-- normal retention sweep. The caller invalidates cursors across this cutover.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.project_view_segments(to_beijing boolean) RETURNS void
LANGUAGE sql SET search_path = pg_catalog AS $$
    WITH portions AS (
        SELECT kind, target_id, utc_day AS day, early_views AS views FROM catalog.activity_view_segments
        UNION ALL
        SELECT kind, target_id, utc_day + CASE WHEN to_beijing THEN 1 ELSE 0 END, late_views
        FROM catalog.activity_view_segments
    ), totals AS (
        SELECT kind, target_id, day, sum(views)::bigint AS views
        FROM portions WHERE views > 0 GROUP BY kind, target_id, day
    ), targets AS (
        SELECT kind, target_id, min(school_id) AS school_id, bool_or(visible) AS visible
        FROM catalog.activity_buckets GROUP BY kind, target_id
    ), planned AS (
        SELECT COALESCE(b.id,
                    t.kind || '/' || translate(encode(convert_to(t.target_id, 'UTF8'), 'base64'), E'+/=\n', '-_')
                        || '/' || to_char(t.day, 'YYYY-MM-DD')) AS id,
               COALESCE(b.kind, t.kind) AS kind, COALESCE(b.target_id, t.target_id) AS target_id,
               COALESCE(b.day, t.day) AS day, COALESCE(b.revision, 0) + 1 AS revision,
               COALESCE(t.views, 0) AS views, COALESCE(b.school_id, s.school_id) AS school_id,
               COALESCE(t.views > 0 AND s.visible, false) AS visible
        FROM catalog.activity_buckets b FULL JOIN totals t USING (kind, target_id, day)
        JOIN targets s ON s.kind = COALESCE(b.kind, t.kind) AND s.target_id = COALESCE(b.target_id, t.target_id)
    ), saved AS (
        INSERT INTO catalog.activity_buckets(id, kind, target_id, school_id, day, first_count, second_count, revision, visible, data)
        SELECT p.id, p.kind, p.target_id, p.school_id, p.day, p.views, 0, p.revision, p.visible,
               jsonb_build_object('source', 'catalog', 'id', p.id,
                   'target', jsonb_build_object('source', 'catalog', 'kind', p.kind, 'id', p.target_id),
                   'day', to_char(p.day, 'YYYY-MM-DD'), 'revision', p.revision, 'visible', p.visible,
                   'metrics', jsonb_build_object('views', p.views))
        FROM planned p
        ON CONFLICT (id) DO UPDATE
        SET first_count = EXCLUDED.first_count, revision = EXCLUDED.revision, visible = EXCLUDED.visible, data = EXCLUDED.data
        RETURNING id, revision, day, data
    ), history AS (
        INSERT INTO catalog.activity_history(id, revision, day, data)
        SELECT id, revision, day, data FROM saved RETURNING id, revision, data
    ), envelopes AS (
        SELECT 'activity:' || encode(sha256(convert_to(id, 'UTF8')), 'hex') || ':' || revision AS event_id,
               id, data FROM history
    )
    INSERT INTO catalog.outbox(id, data)
    SELECT event_id, jsonb_build_object('specversion', '1.0', 'id', event_id, 'source', 'catalog',
        'type', CASE WHEN to_beijing THEN 'discovery.activity.v2' ELSE 'discovery.activity.v1' END,
        'subject', id, 'time', statement_timestamp(), 'data', data)
    FROM envelopes
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.project_view_segments(boolean) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.use_beijing_activity_days(to_beijing boolean) RETURNS void
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    state catalog.activity_calendar%ROWTYPE;
    view_floor date;
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended('catalog:view-retention', 0));
    SELECT * INTO STRICT state FROM catalog.activity_calendar WHERE singleton FOR UPDATE;
    IF state.beijing = to_beijing THEN
        RETURN;
    END IF;
    LOCK TABLE catalog.activity_buckets, catalog.activity_history, catalog.outbox IN SHARE ROW EXCLUSIVE MODE;
    IF NOT state.seeded THEN
        PERFORM catalog.seed_view_segments(clock_timestamp());
    END IF;
    IF EXISTS (
        SELECT FROM catalog.activity_view_segments
        WHERE early_views + late_views > 1000000000
           OR early_views > 1000000000 OR late_views > 1000000000
    ) OR EXISTS (SELECT FROM catalog.activity_buckets WHERE second_count <> 0) THEN
        RAISE EXCEPTION 'invalid catalog view count for activity calendar migration';
    END IF;

    UPDATE catalog.activity_calendar SET switching = true WHERE singleton;
    PERFORM catalog.project_view_segments(to_beijing);
    IF EXISTS (SELECT FROM catalog.activity_buckets WHERE first_count > 1000000000) THEN
        RAISE EXCEPTION 'projected catalog view count exceeds limit';
    END IF;
    -- New complete revisions supersede queued events from the previous
    -- calendar. In particular an old relay cannot read v2 after rollback.
    DELETE FROM catalog.outbox WHERE sent_at IS NULL
      AND data->>'type' = CASE WHEN to_beijing THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END;
    UPDATE catalog.activity_retention SET revision = revision + 1 WHERE singleton;

    SELECT before_day INTO STRICT view_floor FROM catalog.view_retention WHERE singleton;
    UPDATE catalog.view_retention
    SET before_day = CASE WHEN to_beijing THEN GREATEST(state.beijing_view_floor, view_floor)
                          ELSE GREATEST(state.utc_view_floor, view_floor - 1) END
    WHERE singleton;
    UPDATE catalog.activity_calendar SET beijing = to_beijing, seeded = true, switching = false,
        utc_view_floor = CASE WHEN to_beijing THEN view_floor ELSE state.utc_view_floor END,
        beijing_view_floor = CASE WHEN to_beijing THEN state.beijing_view_floor ELSE view_floor END
    WHERE singleton;
    PERFORM pg_notify('catalog_outbox', '');
END;
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.use_beijing_activity_days(boolean) FROM PUBLIC;
SELECT catalog.use_beijing_activity_days(true);
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_requests (
 id text COLLATE "C" PRIMARY KEY,
 school_id text NOT NULL REFERENCES catalog.objects(id),
 teacher_id text NOT NULL REFERENCES catalog.objects(id),
 submitter text NOT NULL CHECK(submitter<>''),
 status text NOT NULL CHECK(status IN ('pending','approved','rejected')),
 revision bigint NOT NULL CHECK(revision>0),
 created_at timestamptz NOT NULL,
 resolved_at timestamptz,
 retention_due_at timestamp GENERATED ALWAYS AS ((resolved_at AT TIME ZONE 'UTC') + interval '12 months') STORED,
 data jsonb NOT NULL CHECK(jsonb_typeof(data)='object'),
 data_bytes integer GENERATED ALWAYS AS (octet_length(data::text)) STORED,
 CHECK(NOT COALESCE((data #> '{value,photo}') ? 'data',false)),
 CHECK((status='pending' AND revision=1 AND resolved_at IS NULL)
       OR (status<>'pending' AND revision>1 AND resolved_at IS NOT NULL AND resolved_at>=created_at))
);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_queue
 ON catalog.teacher_homepage_requests(school_id,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_queue_status
 ON catalog.teacher_homepage_requests(school_id,status,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_owner
 ON catalog.teacher_homepage_requests(school_id,teacher_id,submitter,created_at DESC,id DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_rate
 ON catalog.teacher_homepage_requests(submitter,created_at DESC);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_expiry
 ON catalog.teacher_homepage_requests(retention_due_at,id) WHERE retention_due_at IS NOT NULL;

-- Governance records use the same request scope and are only visible to the
-- approved migration/governance identity. These fields are never API data.
CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_request_holds (
 request_id text COLLATE "C" PRIMARY KEY REFERENCES catalog.teacher_homepage_requests(id) ON DELETE CASCADE,
 reference text NOT NULL CHECK(char_length(btrim(reference)) BETWEEN 1 AND 160),
 basis text NOT NULL CHECK(char_length(btrim(basis)) BETWEEN 1 AND 2000),
 purpose text NOT NULL CHECK(char_length(btrim(purpose)) BETWEEN 1 AND 2000),
 end_condition text NOT NULL CHECK(char_length(btrim(end_condition)) BETWEEN 1 AND 2000),
 registered_at timestamptz NOT NULL DEFAULT CURRENT_TIMESTAMP,
 review_at timestamptz NOT NULL,
 retain_until timestamptz NOT NULL,
 released_at timestamptz,
 CHECK(registered_at<=review_at AND review_at<=retain_until AND registered_at<retain_until),
 CHECK(released_at IS NULL OR released_at>=registered_at)
);

CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_request_photos (
 request_id text COLLATE "C" PRIMARY KEY REFERENCES catalog.teacher_homepage_requests(id) ON DELETE CASCADE,
 photo_id text NOT NULL,
 media_type text NOT NULL CHECK(media_type IN ('image/jpeg','image/png')),
 width integer NOT NULL CHECK(width BETWEEN 1 AND 4096),
 height integer NOT NULL CHECK(height BETWEEN 1 AND 4096),
 data bytea CHECK(octet_length(data) BETWEEN 1 AND 2097152),
 CHECK(width::bigint * height <= 8388608),
 CHECK(photo_id = encode(sha256(data),'hex'))
);
ALTER TABLE catalog.teacher_homepage_request_photos ALTER COLUMN data DROP NOT NULL;

CREATE TABLE IF NOT EXISTS catalog.teacher_homepage_request_replays (
 key text PRIMARY KEY REFERENCES catalog.replays(key) ON DELETE CASCADE
  CHECK(key ~ '^teacher-homepage-request-(submit|resolve):[0-9a-f]{64}$'),
 request_id text COLLATE "C" NOT NULL REFERENCES catalog.teacher_homepage_requests(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_request_replay_target
 ON catalog.teacher_homepage_request_replays(request_id);

REVOKE ALL ON TABLE catalog.teacher_homepage_requests,catalog.teacher_homepage_request_photos,
 catalog.teacher_homepage_request_replays,catalog.teacher_homepage_request_holds FROM PUBLIC;

CREATE INDEX IF NOT EXISTS catalog_teacher_homepage_audit_expiry
 ON catalog.audit (((audit_time AT TIME ZONE 'UTC') + interval '12 months'),id COLLATE "C")
 WHERE audit_action LIKE 'catalog.teacher-homepage-request.%'
  OR audit_action LIKE 'catalog.teacher-sites.homepage-%'
  OR audit_action IN ('catalog.teacher-sites.request-resolved.v1','catalog.teacher-sites.requests-viewed.v1',
                      'catalog.teacher-sites.request-viewed.v1','catalog.teacher-sites.request-photo-viewed.v1');

-- A hold update and the audit sweep must use the same order even when the
-- requester row is not itself due for deletion.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.lock_teacher_homepage_legal_hold() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $$
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('catalog:teacher-homepage-legal-hold',0));
 RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.lock_teacher_homepage_legal_hold() FROM PUBLIC;
CREATE OR REPLACE TRIGGER lock_teacher_homepage_legal_hold BEFORE INSERT OR UPDATE OR DELETE
 ON catalog.teacher_homepage_request_holds FOR EACH STATEMENT EXECUTE FUNCTION catalog.lock_teacher_homepage_legal_hold();

-- Run by the existing approved Catalog governance identity. Keep the hold
-- write and its audit record inseparable, even for an extension or release.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.register_teacher_homepage_request_hold(
 p_request_id text,p_reference text,p_basis text,p_purpose text,p_end_condition text,
 p_review_at timestamptz,p_retain_until timestamptz,p_actor text
) RETURNS void LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $$
DECLARE changed_at timestamptz := clock_timestamp();
BEGIN
 IF COALESCE(char_length(btrim(p_actor)),0) NOT BETWEEN 1 AND 256 THEN
  RAISE EXCEPTION 'invalid governance actor' USING ERRCODE='22023';
 END IF;
 INSERT INTO catalog.teacher_homepage_request_holds(
  request_id,reference,basis,purpose,end_condition,registered_at,review_at,retain_until)
 VALUES(p_request_id,p_reference,p_basis,p_purpose,p_end_condition,changed_at,p_review_at,p_retain_until)
 ON CONFLICT(request_id) DO UPDATE SET reference=excluded.reference,basis=excluded.basis,purpose=excluded.purpose,
  end_condition=excluded.end_condition,registered_at=excluded.registered_at,review_at=excluded.review_at,
  retain_until=excluded.retain_until,released_at=NULL;
 INSERT INTO catalog.audit(id,result,audit_actor,audit_target,audit_action,audit_school,audit_time,data)
 SELECT gen_random_uuid()::text,'success',p_actor,'teacher-homepage-request/'||r.id,
  'catalog.teacher-homepage-request.hold-registered.v1',r.school_id,changed_at,jsonb_build_object('reference',p_reference)
 FROM catalog.teacher_homepage_requests r WHERE r.id=p_request_id;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.register_teacher_homepage_request_hold(text,text,text,text,text,timestamptz,timestamptz,text) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.release_teacher_homepage_request_hold(p_request_id text,p_actor text)
RETURNS boolean LANGUAGE plpgsql SET search_path=pg_catalog,pg_temp AS $$
DECLARE
 changed_at timestamptz := clock_timestamp();
 hold_reference text;
BEGIN
 IF COALESCE(char_length(btrim(p_actor)),0) NOT BETWEEN 1 AND 256 THEN
  RAISE EXCEPTION 'invalid governance actor' USING ERRCODE='22023';
 END IF;
 UPDATE catalog.teacher_homepage_request_holds SET released_at=changed_at
  WHERE request_id=p_request_id AND released_at IS NULL RETURNING reference INTO hold_reference;
 IF NOT FOUND THEN
  RETURN false;
 END IF;
 INSERT INTO catalog.audit(id,result,audit_actor,audit_target,audit_action,audit_school,audit_time,data)
 SELECT gen_random_uuid()::text,'success',p_actor,'teacher-homepage-request/'||r.id,
  'catalog.teacher-homepage-request.hold-released.v1',r.school_id,changed_at,jsonb_build_object('reference',hold_reference)
 FROM catalog.teacher_homepage_requests r WHERE r.id=p_request_id;
 RETURN true;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.release_teacher_homepage_request_hold(text,text) FROM PUBLIC;

-- The maintenance login can call this specific operation without obtaining
-- access to private request data, direct DELETE, or authority over legal holds.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.cleanup_teacher_homepage_requests() RETURNS bigint
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog,pg_temp AS $$
DECLARE
 cutoff timestamp := clock_timestamp() AT TIME ZONE 'UTC';
 request_ids text[];
 audit_ids text[];
 removed_requests bigint := 0;
 removed_audit bigint := 0;
BEGIN
 IF NOT pg_try_advisory_xact_lock(hashtextextended('catalog:teacher-homepage-legal-hold',0)) THEN
  RETURN 0;
 END IF;
 SELECT ARRAY(
  SELECT r.id FROM catalog.teacher_homepage_requests r
  WHERE r.retention_due_at<=cutoff AND NOT EXISTS (
   SELECT 1 FROM catalog.teacher_homepage_request_holds h WHERE h.request_id=r.id
   AND h.released_at IS NULL AND (h.retain_until AT TIME ZONE 'UTC')>cutoff)
  ORDER BY r.retention_due_at,r.id LIMIT 1000 FOR UPDATE SKIP LOCKED
 ) INTO request_ids;
 IF cardinality(request_ids)>0 THEN
  DELETE FROM catalog.replays p USING catalog.teacher_homepage_request_replays l
   WHERE p.key=l.key AND l.request_id=ANY(request_ids);
  DELETE FROM catalog.teacher_homepage_requests WHERE id=ANY(request_ids);
  GET DIAGNOSTICS removed_requests=ROW_COUNT;
 END IF;

 SELECT ARRAY(
  SELECT a.id FROM catalog.audit a
  WHERE (a.audit_action LIKE 'catalog.teacher-homepage-request.%'
   OR a.audit_action LIKE 'catalog.teacher-sites.homepage-%'
   OR a.audit_action IN ('catalog.teacher-sites.request-resolved.v1','catalog.teacher-sites.requests-viewed.v1',
                         'catalog.teacher-sites.request-viewed.v1','catalog.teacher-sites.request-photo-viewed.v1'))
  AND (a.audit_time AT TIME ZONE 'UTC') + interval '12 months'<=cutoff
  AND NOT EXISTS (SELECT 1 FROM catalog.teacher_homepage_request_holds h
   WHERE a.audit_target LIKE 'teacher-homepage-request/%'
    AND h.request_id=substr(a.audit_target,length('teacher-homepage-request/')+1)
    AND h.released_at IS NULL AND (h.retain_until AT TIME ZONE 'UTC')>cutoff)
  ORDER BY (a.audit_time AT TIME ZONE 'UTC') + interval '12 months',a.id COLLATE "C"
  LIMIT (1000-removed_requests) FOR UPDATE OF a SKIP LOCKED
 ) INTO audit_ids;
 IF cardinality(audit_ids)>0 THEN
  DELETE FROM catalog.audit WHERE id=ANY(audit_ids);
  GET DIAGNOSTICS removed_audit=ROW_COUNT;
 END IF;
 RETURN removed_requests+removed_audit;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.cleanup_teacher_homepage_requests() FROM PUBLIC;
CREATE INDEX IF NOT EXISTS teacher_image_request_digest ON catalog.teacher_homepage_request_photos(photo_id) WHERE data IS NULL;
CREATE TABLE IF NOT EXISTS catalog.teacher_portrait_exclusions (
 school_id text NOT NULL REFERENCES catalog.objects(id),
 digest text NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
 site_ids text[] NOT NULL CHECK (cardinality(site_ids) BETWEEN 1 AND 100),
 PRIMARY KEY(school_id,digest)
);
REVOKE ALL ON catalog.teacher_portrait_exclusions FROM PUBLIC;

-- Old importers also pass this point before uploading any source image.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.check_teacher_site_portrait() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
 IF EXISTS (SELECT FROM catalog.teacher_portrait_exclusions WHERE school_id=NEW.school_id AND digest=NEW.photo_id) THEN
  RAISE EXCEPTION 'excluded site portrait' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END
$$;
-- +goose StatementEnd
CREATE OR REPLACE TRIGGER teacher_site_portrait_policy BEFORE INSERT OR UPDATE OF school_id,photo_id
 ON catalog.teacher_homepage_sites FOR EACH ROW WHEN (NEW.photo_id <> '')
 EXECUTE FUNCTION catalog.check_teacher_site_portrait();
-- The school adapter has already resolved source-specific codes to Catalog codes.
-- Compare numeric strings by significant length, then digits, without integer overflow.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.department_order_key(code text, name text, id text)
RETURNS text[] LANGUAGE sql IMMUTABLE PARALLEL SAFE SET search_path=pg_catalog AS $$
 WITH normalized AS (SELECT btrim(COALESCE(code,'')) AS value),
 parts AS (SELECT value, CASE WHEN value ~ '^[0-9]+$' THEN '0' WHEN value ~ '^B[0-9]+$' THEN '1'
                             WHEN value<>'' THEN '2' ELSE '3' END AS class,
                 ltrim(regexp_replace(value,'^B',''),'0') AS digits FROM normalized)
 SELECT CASE WHEN class IN ('0','1') THEN ARRAY[class,lpad(length(digits)::text,10,'0'),digits,name,id]
             ELSE ARRAY[class,value,name,id] END FROM parts
$$;
-- +goose StatementEnd

ALTER TABLE catalog.objects ADD COLUMN IF NOT EXISTS department_sort_key text[] COLLATE "C";
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.set_department_sort_key() RETURNS trigger
LANGUAGE plpgsql SET search_path=pg_catalog AS $$
BEGIN
 NEW.department_sort_key := catalog.department_order_key(NEW.data->'object'->>'code',NEW.name,NEW.id);
 RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE OR REPLACE TRIGGER catalog_department_sort_key BEFORE INSERT OR UPDATE OF data,name,id,kind ON catalog.objects
 FOR EACH ROW WHEN (NEW.kind='department') EXECUTE FUNCTION catalog.set_department_sort_key();
-- +goose StatementBegin
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM catalog.objects WHERE kind='department' AND department_sort_key IS NULL) THEN
  UPDATE catalog.objects SET department_sort_key=catalog.department_order_key(data->'object'->>'code',name,id)
  WHERE kind='department' AND department_sort_key IS NULL;
 END IF;
END $$;
-- +goose StatementEnd
CREATE INDEX IF NOT EXISTS catalog_departments_in_order ON catalog.objects(school_id,department_sort_key) WHERE kind='department';

ALTER TABLE catalog.projection_objects ADD COLUMN IF NOT EXISTS department_sort_order integer;
CREATE INDEX IF NOT EXISTS projection_departments_in_order ON catalog.projection_objects(version,department_sort_order) WHERE kind='department';
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.rank_projection_departments(generation bigint) RETURNS void
LANGUAGE sql SET search_path=pg_catalog AS $$
 WITH ranked AS (
  SELECT id,row_number() OVER (ORDER BY catalog.department_order_key(data->>'code',name,id) COLLATE "C")::integer AS position
  FROM catalog.projection_objects WHERE version=generation AND kind='department'
 )
 UPDATE catalog.projection_objects o SET department_sort_order=r.position FROM ranked r
 WHERE o.version=generation AND o.id=r.id AND o.department_sort_order IS DISTINCT FROM r.position
$$;
-- +goose StatementEnd

-- Existing default pages contain an ordered JSON array. Reorder just this array
-- in the same transaction as its generation's ranks, retaining all facet counts.
-- +goose StatementBegin
DO $$ DECLARE gen bigint;
BEGIN
 FOR gen IN SELECT DISTINCT version FROM catalog.projection_objects WHERE kind='department' AND department_sort_order IS NULL LOOP
  PERFORM catalog.rank_projection_departments(gen);
  UPDATE catalog.projection_selections s SET data=jsonb_set(s.data,'{department_facets}',
   COALESCE((SELECT jsonb_agg(f.item ORDER BY d.department_sort_order)
    FROM jsonb_array_elements(s.data->'department_facets') f(item)
    JOIN catalog.projection_objects d ON d.version=s.version AND d.id=f.item->>'id' AND d.kind='department'),'[]'::jsonb))
  WHERE s.version=gen;
 END LOOP;
END $$;
-- +goose StatementEnd
-- A NULL checkpoint denotes a completed generation. Old readers still resolve
-- every object through the published head, never through the newest version.
ALTER TABLE catalog.projection_generations
 ADD COLUMN IF NOT EXISTS format_version integer NOT NULL DEFAULT 0,
 ADD COLUMN IF NOT EXISTS build_step integer,
 ADD COLUMN IF NOT EXISTS build_base bigint;
CREATE UNIQUE INDEX IF NOT EXISTS catalog_one_projection_draft
 ON catalog.projection_generations(school_id) WHERE build_step IS NOT NULL;

-- Term order is part of the source snapshot. Idempotent writes do not invalidate
-- a checkpoint unless a stored row actually changes.
CREATE OR REPLACE TRIGGER invalidate_projection_term_order AFTER INSERT OR UPDATE OR DELETE ON catalog.term_orders
 FOR EACH ROW EXECUTE FUNCTION catalog.invalidate_directory();
CREATE OR REPLACE TRIGGER invalidate_projection_term_truncate AFTER TRUNCATE ON catalog.term_orders
 FOR EACH STATEMENT EXECUTE FUNCTION catalog.invalidate_directory();

-- Only the short head change fences the revision. The application role retains
-- SELECT-only access to the global revision and cannot change its value.
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.check_projection_source_revision() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
DECLARE expected bigint; current_revision bigint;
BEGIN
 SELECT source_revision INTO expected FROM catalog.projection_generations
 WHERE version=NEW.version AND school_id=NEW.school_id AND build_step IS NOT NULL;
 IF FOUND THEN
  SELECT revision INTO current_revision FROM catalog.directory_revision WHERE singleton FOR SHARE NOWAIT;
  IF current_revision IS DISTINCT FROM expected THEN RAISE EXCEPTION 'projection_source_changed' USING ERRCODE='40001'; END IF;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.check_projection_source_revision() FROM PUBLIC;
CREATE OR REPLACE TRIGGER check_projection_revision BEFORE INSERT OR UPDATE ON catalog.projection_heads
 FOR EACH ROW EXECUTE FUNCTION catalog.check_projection_source_revision();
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.is_opaque_address(typ text, addr text) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT addr COLLATE "C" ~ ('^'||typ||'-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$')
$$;
-- +goose StatementEnd

-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.assign_address(text,text,text,text) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.course_address_base(code text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
 SELECT CASE WHEN code COLLATE "C" ~ '^[A-Za-z0-9._~-]{1,128}$' AND code NOT IN ('.','..') THEN code ELSE '' END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.publish_object_address(text,text,text,text,jsonb) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.former_address_bases(data jsonb) RETURNS SETOF text
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT catalog.course_address_base(value)
 FROM jsonb_array_elements_text(COALESCE(NULLIF(data->'former_codes','null'),'[]'))
 WHERE catalog.course_address_base(value)<>''
$$;
-- +goose StatementEnd

-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.sync_source_address() FROM PUBLIC;
CREATE OR REPLACE TRIGGER reserve_public_address AFTER INSERT OR UPDATE ON catalog.objects
 FOR EACH ROW WHEN (NEW.kind IN ('course','teacher')) EXECUTE FUNCTION catalog.sync_source_address();

DROP TRIGGER IF EXISTS reserve_sport_address ON catalog.projection_objects;
DROP FUNCTION IF EXISTS catalog.sync_sport_address();
DROP FUNCTION IF EXISTS catalog.reserve_sport_address(bigint,text,text);
DROP FUNCTION IF EXISTS catalog.reserve_source_address(text,text,text,jsonb);

-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.publish_projection_addresses(bigint) FROM PUBLIC;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.sync_projection_addresses() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$
BEGIN
 PERFORM catalog.publish_projection_addresses(NEW.version);
 RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.sync_projection_addresses() FROM PUBLIC;
CREATE OR REPLACE TRIGGER publish_directory_addresses AFTER INSERT OR UPDATE OF version ON catalog.projection_heads
 FOR EACH ROW EXECUTE FUNCTION catalog.sync_projection_addresses();

-- +goose StatementBegin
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
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.address_field(obj text) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT COALESCE((SELECT jsonb_build_object('address_id',address) FROM catalog.addresses WHERE object_id=obj AND current),'{}'::jsonb)
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.address_refs(refs jsonb) RETURNS jsonb LANGUAGE sql STABLE AS $$
 SELECT COALESCE(jsonb_agg(r.value || catalog.address_field(r.value->>'id') ORDER BY r.ord),'[]'::jsonb)
 FROM jsonb_array_elements(refs) WITH ORDINALITY AS r(value,ord)
$$;
-- +goose StatementEnd
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.projection_discovery_teachers(ver bigint)
RETURNS TABLE(course_id text, teacher_ids jsonb)
LANGUAGE sql STABLE SET search_path=pg_catalog AS $$
 SELECT r.course_id,jsonb_agg(DISTINCT r.teacher_id COLLATE "C" ORDER BY r.teacher_id COLLATE "C")
 FROM catalog.projection_relations r
 JOIN catalog.projection_objects teacher ON teacher.version=r.version AND teacher.id=r.teacher_id
 WHERE r.version=ver AND teacher.kind='teacher' AND teacher.visible
 GROUP BY r.course_id
$$;
-- +goose StatementEnd

-- Completed generations contain the source relations needed to fill the new
-- field before Search's initial rebuild. Existing event IDs and receipts stay
-- intact. Incomplete generations are rebuilt under the new format.
-- +goose StatementBegin
DO $$
DECLARE generation record;
BEGIN
 FOR generation IN SELECT version,format_version FROM catalog.projection_generations
  WHERE build_step IS NULL AND format_version<2
 LOOP
  UPDATE catalog.projection_documents d
  SET data=d.data||jsonb_build_object('teacher_ids',relation.teacher_ids)
  FROM catalog.projection_discovery_teachers(generation.version) relation
  WHERE d.version=generation.version AND d.id=relation.course_id
   AND (d.data->>'visible')::boolean AND NOT (d.data?'teacher_ids');
  -- Format 0 still needs the independent configured-projection rebuild.
  IF generation.format_version=1 THEN
   UPDATE catalog.projection_generations SET format_version=2 WHERE version=generation.version;
  END IF;
 END LOOP;
END $$;
-- +goose StatementEnd
-- Canonical objects are retained on deactivation. Their public aliases remain
-- stable when source metadata is replaced or the object is reactivated.
ALTER TABLE catalog.objects ADD COLUMN IF NOT EXISTS public_reference uuid;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.object_reference_needs_issuance(typ text, id text) RETURNS boolean
LANGUAGE sql IMMUTABLE SET search_path=pg_catalog AS $$
 SELECT typ<>'school' AND id COLLATE "C" !~ '^(buaa|sports|display):[a-z_]{1,32}:[0-9a-f]{32}$'
$$;
-- +goose StatementEnd

-- The first migration fills legacy rows before enforcing immutability. On a
-- rerun every existing row already has exactly the representation it needs.
UPDATE catalog.objects SET public_reference=gen_random_uuid()
 WHERE public_reference IS NULL AND catalog.object_reference_needs_issuance(kind,id);
CREATE UNIQUE INDEX IF NOT EXISTS catalog_object_public_reference ON catalog.objects(public_reference)
 WHERE public_reference IS NOT NULL;

-- +goose StatementBegin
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
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.issue_public_object_reference() FROM PUBLIC;
CREATE OR REPLACE TRIGGER issue_public_object_reference BEFORE INSERT OR UPDATE OF public_reference ON catalog.objects
 FOR EACH ROW EXECUTE FUNCTION catalog.issue_public_object_reference();
