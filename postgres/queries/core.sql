-- name: AdvisoryLock :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0));

-- name: AdvisoryLockShared :exec
SELECT pg_advisory_xact_lock_shared(hashtextextended($1::text, 0));

-- name: SetTxRepeatableReadOnly :exec
SET TRANSACTION ISOLATION LEVEL REPEATABLE READ, READ ONLY;

-- name: SetLocalJitOff :exec
SET LOCAL jit = off;

-- name: SetLocalLockTimeout3s :exec
SET LOCAL lock_timeout = '3s';

-- name: HasUseBeijingActivityDays :one
SELECT (to_regprocedure('catalog.use_beijing_activity_days(boolean)') IS NOT NULL)::boolean AS exists;

-- name: UseBeijingActivityDaysFalse :exec
SELECT catalog.use_beijing_activity_days(false);

-- name: GetObject :one
SELECT data FROM catalog.objects WHERE id = $1;

-- name: InsertHistory :exec
INSERT INTO catalog.history(id, revision, data) VALUES($1, $2, $3);

-- name: UpsertObject :exec
INSERT INTO catalog.objects(id, school_id, kind, name, department_id, category_id, nature_id, course_id, term_id, term_course_id, class_id, teacher_id, data)
VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
ON CONFLICT(id) DO UPDATE SET
  name = excluded.name,
  department_id = excluded.department_id,
  category_id = excluded.category_id,
  nature_id = excluded.nature_id,
  course_id = excluded.course_id,
  term_id = excluded.term_id,
  term_course_id = excluded.term_course_id,
  class_id = excluded.class_id,
  teacher_id = excluded.teacher_id,
  data = excluded.data;

-- name: AdvanceSourceRevision :exec
UPDATE catalog.objects SET data = jsonb_set(data, '{source_revision}', to_jsonb($2::bigint)) WHERE id = $1;

-- name: GetReplay :one
SELECT data FROM catalog.replays WHERE key = $1;

-- name: UpsertReplay :exec
INSERT INTO catalog.replays(key, expires_at, data)
VALUES($1, $2, $3)
ON CONFLICT(key) DO UPDATE SET
  expires_at = excluded.expires_at,
  data = excluded.data;

-- name: PruneReplays :execrows
DELETE FROM catalog.replays
WHERE key IN (
  SELECT r.key FROM catalog.replays r
  WHERE r.expires_at IS NOT NULL AND r.expires_at < $1
  ORDER BY r.expires_at, r.key
  LIMIT $2
  FOR UPDATE SKIP LOCKED
);

-- name: InsertAudit :exec
INSERT INTO catalog.audit(id, reason, result, audit_actor, audit_target, audit_action, audit_school, audit_time, data)
VALUES($1, $2, $3, $4, $5, $6, $7, $8, $9);

-- name: HasAssignment :one
SELECT EXISTS(
  SELECT 1 FROM catalog.objects
  WHERE kind = 'assignment'
    AND class_id IN (SELECT catalog.canonical($1::text) UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = catalog.canonical($1::text))
    AND teacher_id IN (SELECT catalog.canonical($2::text) UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = catalog.canonical($2::text))
)::boolean AS exists;

-- name: CheckRuntimeBase :one
SELECT (
  rolsuper OR rolcreaterole OR rolcreatedb OR rolbypassrls
  OR has_schema_privilege(current_user, 'catalog', 'CREATE')
  OR has_database_privilege(current_user, current_database(), 'CREATE')
  OR pg_has_role(current_user, 'pg_read_all_data', 'MEMBER')
  OR pg_has_role(current_user, 'pg_write_all_data', 'MEMBER')
  OR (to_regclass('catalog.goose_db_version') IS NOT NULL AND has_table_privilege(current_user, 'catalog.goose_db_version', 'INSERT,UPDATE,DELETE,TRUNCATE'))
  OR (to_regclass('catalog.schema_migration_checksums') IS NOT NULL AND has_table_privilege(current_user, 'catalog.schema_migration_checksums', 'INSERT,UPDATE,DELETE,TRUNCATE'))
  OR EXISTS(SELECT 1 FROM pg_catalog.pg_namespace WHERE nspname NOT IN ('catalog', 'public', 'information_schema') AND nspname NOT LIKE 'pg_%' AND has_schema_privilege(current_user, oid, 'USAGE'))
)::boolean AS unsafe
FROM pg_catalog.pg_roles
WHERE rolname = current_user;

-- name: CheckRuntimeTeacherDirectory :one
SELECT (
  has_table_privilege(current_user, 'catalog.teacher_directory', 'SELECT')
  AND has_table_privilege(current_user, 'catalog.teacher_site_sources', 'SELECT')
  AND has_table_privilege(current_user, 'catalog.teacher_refresh_runs', 'SELECT,INSERT,UPDATE')
  AND has_table_privilege(current_user, 'catalog.teacher_refresh_schedules', 'SELECT,INSERT,UPDATE')
  AND has_table_privilege(current_user, 'catalog.teacher_unmatched_sites', 'SELECT,INSERT,DELETE')
  AND has_table_privilege(current_user, 'catalog.teacher_unmatched_snapshots', 'SELECT,INSERT,UPDATE')
  AND (SELECT bool_and(has_table_privilege(current_user, 'catalog.' || name, verb))
    FROM unnest(ARRAY['teacher_homepage_sites', 'teacher_homepage_photos', 'teacher_homepage_teachers', 'teacher_homepage_decisions', 'teacher_homepage_review_state',
      'teacher_homepage_controls', 'teacher_homepage_allowlists', 'teacher_homepage_override_photos']) name
    CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'UPDATE']) verb)
  AND has_table_privilege(current_user, 'catalog.teacher_homepage_requests', 'SELECT')
  AND (SELECT bool_and(has_column_privilege(current_user, 'catalog.teacher_homepage_requests', name, 'INSERT'))
    FROM unnest(ARRAY['id', 'school_id', 'teacher_id', 'submitter', 'status', 'revision', 'created_at', 'data']) name)
  AND (SELECT bool_and(has_column_privilege(current_user, 'catalog.teacher_homepage_requests', name, 'UPDATE'))
    FROM unnest(ARRAY['status', 'revision', 'resolved_at', 'data']) name)
  AND (SELECT bool_and(has_table_privilege(current_user, 'catalog.' || name, 'DELETE'))
    FROM unnest(ARRAY['teacher_homepage_sites', 'teacher_homepage_photos', 'teacher_homepage_teachers', 'teacher_homepage_override_photos']) name)
  AND has_table_privilege(current_user, 'catalog.teacher_avatar_cache', 'SELECT,INSERT,DELETE')
  AND has_table_privilege(current_user, 'catalog.teacher_homepage_request_photos', 'SELECT')
  AND has_table_privilege(current_user, 'catalog.teacher_homepage_request_photos', 'INSERT')
  AND (SELECT bool_and(has_table_privilege(current_user, 'catalog.' || name, verb))
    FROM unnest(ARRAY['teacher_homepage_body_images', 'teacher_homepage_body_refs']) name
    CROSS JOIN unnest(ARRAY['SELECT', 'INSERT', 'DELETE']) verb)
  AND has_table_privilege(current_user, 'catalog.teacher_homepage_request_replays', 'INSERT')
  AND has_sequence_privilege(current_user, pg_get_serial_sequence('catalog.teacher_refresh_runs', 'position'), 'USAGE')
)::boolean AS ready;

-- name: CheckRuntimeProjectionTables :one
SELECT bool_and(has_table_privilege(current_user, 'catalog.' || name, 'SELECT,INSERT,UPDATE,DELETE'))::boolean AS ready
FROM unnest(ARRAY['term_orders', 'projection_generations', 'projection_heads', 'projection_failures', 'projection_pending', 'projection_rebuild_runs', 'projection_imports', 'projection_objects', 'projection_sports_sources', 'projection_sports_classes', 'projection_variants', 'projection_relations', 'projection_teaching_history', 'projection_options', 'projection_aliases', 'projection_summaries', 'projection_documents', 'projection_selections']) name;

-- name: CheckRuntimeProjectionCols :one
SELECT (
  has_column_privilege(current_user, 'catalog.projection_generations', 'build_step', 'UPDATE')
  AND has_column_privilege(current_user, 'catalog.projection_generations', 'format_version', 'SELECT')
  AND has_column_privilege(current_user, 'catalog.projection_objects', 'category_remapped', 'INSERT')
  AND has_function_privilege(current_user, 'catalog.analyze_directory_projection()', 'EXECUTE')
  AND has_sequence_privilege(current_user, pg_get_serial_sequence('catalog.projection_rebuild_runs', 'position'), 'USAGE')
)::boolean AS ready;

-- name: GetListCursorKey :one
SELECT key FROM catalog.list_cursor_key WHERE singleton;

-- name: GetDirectoryRevision :one
SELECT revision FROM catalog.directory_revision WHERE singleton;

-- name: GetFilterOptionsVersion :one
SELECT (
  COALESCE((SELECT revision FROM catalog.directory_revision WHERE singleton), 0)::text || ':' ||
  COALESCE((SELECT version FROM catalog.projection_heads WHERE school_id = $1::text), 0)::text || ':' ||
  COALESCE((SELECT (EXTRACT(EPOCH FROM updated_at) * 1000000)::bigint FROM catalog.projection_pending WHERE school_id = $1::text AND cardinality(homepage_revoked_ids) + cardinality(verified_teachers_unavailable_ids) > 0), 0)::text || ':' ||
  COALESCE((SELECT revision FROM catalog.teacher_homepage_allowlists WHERE school_id = $1::text), 0)::text || ':' ||
  COALESCE((SELECT sum(revision) FROM catalog.teacher_homepage_controls WHERE school_id = $1::text), 0)::text
)::text AS version;

-- name: ListCourseIdentityObjects :many
SELECT data FROM catalog.objects WHERE id = ANY($1::text[]) ORDER BY id;

-- name: GetCourseIdentityRedirects :one
SELECT COALESCE(jsonb_object_agg(alias_id, canonical_id), '{}'::jsonb)::jsonb AS redirects
FROM catalog.redirects
WHERE alias_id = ANY($1::text[]) OR canonical_id = ANY($1::text[]);

-- name: InsertCourseRedirects :exec
INSERT INTO catalog.redirects(alias_id, canonical_id, reason, created_at)
SELECT m->>'source_id', m->>'target_id', $2::text, $3::timestamptz
FROM jsonb_array_elements($1::jsonb) AS m;

-- name: CheckIssuedReferences :one
SELECT (
  has_column_privilege(current_user, 'catalog.objects', 'public_reference', 'SELECT')
  AND EXISTS(SELECT FROM pg_catalog.pg_trigger WHERE tgrelid = 'catalog.objects'::regclass
    AND tgname = 'issue_public_object_reference' AND tgenabled IN ('O', 'A'))
)::boolean AS ready;

-- name: ListPublicReferences :many
SELECT id, COALESCE($1::text || public_reference::text, id)::text AS ref
FROM catalog.objects
WHERE id = ANY($2::text[]) AND (public_reference IS NOT NULL OR kind = 'school');

-- name: ListInternalReferences :many
SELECT ($1::text || public_reference::text)::text AS ref, id
FROM catalog.objects
WHERE public_reference = ANY(($2::text[])::uuid[]);

-- name: GetAuditRetentionEpoch :one
SELECT revision FROM catalog.audit_retention WHERE singleton;

-- name: GetCurrentSnapshot :one
SELECT pg_current_snapshot()::text AS snapshot;

-- name: ListAuditRecords :many
SELECT id::text, audit_actor, audit_target, audit_action, audit_school, audit_group, reason, result, audit_time
FROM catalog.audit a
WHERE pg_visible_in_snapshot(recorded_xid, $1::text::pg_snapshot)
  AND EXISTS(
    SELECT 1 FROM jsonb_array_elements($2::jsonb) s
    WHERE (s->>'school' = '*' OR s->>'school' = a.audit_school)
      AND (s->>'group' = '*' OR s->>'group' = a.audit_group)
      AND (s->>'module') IN ('*', 'catalog')
  )
  AND ($3::text = '' OR audit_actor = $3::text)
  AND ($4::text = '' OR audit_target = $4::text)
  AND ($5::text = '' OR audit_action = $5::text)
  AND ($6::timestamptz IS NULL OR audit_time >= $6::timestamptz)
  AND audit_time < $7::timestamptz
  AND ($8::timestamptz IS NULL OR (audit_time, 'catalog' COLLATE "C", id::text COLLATE "C") < ($8::timestamptz, $9::text COLLATE "C", $10::text COLLATE "C"))
ORDER BY audit_time DESC, id::text COLLATE "C" DESC
LIMIT $11;

-- name: GetPublicObject :one
SELECT (
  (catalog.public_object(o.data->'object') || catalog.address_field(o.id))
  || CASE WHEN o.kind = 'term' THEN jsonb_build_object('term_order_key', COALESCE(tr.sort_key, 0)) ELSE '{}'::jsonb END
  || CASE WHEN o.id <> $1::text THEN jsonb_build_object('id', $1::text, 'canonical_id', o.id) ELSE '{}'::jsonb END
)::jsonb AS data
FROM catalog.objects o
LEFT JOIN catalog.term_orders tr ON tr.id = o.id AND tr.school_id = o.school_id
WHERE o.id = catalog.canonical($1::text)
  AND (
    $2::boolean = false
    OR o.kind <> 'teacher'
    OR EXISTS(
      SELECT 1 FROM catalog.teacher_directory td
      WHERE td.teacher_id = o.id AND td.school_id = o.school_id
        AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
    )
  );

-- name: GetMaintenanceProjectedObject :one
SELECT (
  o.data || catalog.address_field(o.id)
  || CASE WHEN o.id <> $1::text THEN jsonb_build_object('id', $1::text, 'canonical_id', o.id) ELSE '{}'::jsonb END
)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_objects o ON o.version = h.version
WHERE o.id = COALESCE((SELECT canonical_id FROM catalog.projection_aliases a WHERE a.version = h.version AND a.alias_id = $1::text), $1::text)
  AND NOT EXISTS(SELECT 1 FROM catalog.objects src WHERE src.id = o.id);

-- name: ListProjectedResolveIDs :many
SELECT $2::text AS id
UNION
SELECT a.alias_id FROM catalog.projection_heads h
JOIN catalog.projection_aliases a ON a.version = h.version
WHERE h.school_id = $1::text AND a.canonical_id = $2::text
ORDER BY id
LIMIT 1001;

-- name: ListResolveIDs :many
SELECT id FROM catalog.objects WHERE id = catalog.canonical($1::text)
UNION
SELECT alias_id FROM catalog.redirects WHERE canonical_id = catalog.canonical($1::text)
ORDER BY id
LIMIT 1001;

-- name: RepointRedirects :exec
UPDATE catalog.redirects SET canonical_id = $2 WHERE canonical_id = $1;

-- name: InsertRedirect :exec
INSERT INTO catalog.redirects(alias_id, canonical_id, reason, created_at) VALUES($1, $2, $3, $4);

-- name: HasSchoolRedirects :one
SELECT EXISTS(SELECT 1 FROM catalog.redirects r JOIN catalog.objects o ON o.id = r.alias_id WHERE o.school_id = $1)::boolean AS exists;

-- name: ListDuplicateTermCourses :many
SELECT id, canonical::text FROM (
  SELECT o.id, first_value(o.id) OVER(PARTITION BY catalog.canonical(o.course_id), o.term_id ORDER BY (o.course_id = catalog.canonical(o.course_id)) DESC, o.id) AS canonical
  FROM catalog.objects o
  WHERE o.school_id = $1 AND o.kind = 'term_course' AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
) x
WHERE id <> canonical
LIMIT 1001;

-- name: ListDuplicateAssignments :many
SELECT id, canonical::text FROM (
  SELECT o.id, first_value(o.id) OVER(PARTITION BY catalog.canonical(o.class_id), catalog.canonical(o.teacher_id) ORDER BY o.id) AS canonical
  FROM catalog.objects o
  WHERE o.school_id = $1 AND o.kind = 'assignment' AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
) x
WHERE id <> canonical
LIMIT 1001;

-- name: GetAddressObjectID :one
SELECT object_id FROM catalog.addresses
WHERE school_id = $1 AND kind = $2 AND address = $3
  AND ((kind = 'course' AND base <> '') OR catalog.is_opaque_address(kind, address));

-- name: CanonicalID :one
SELECT catalog.canonical($1::text)::text AS id;
