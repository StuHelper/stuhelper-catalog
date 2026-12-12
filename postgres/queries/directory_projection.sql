-- name: ListOperationalProjectionMetrics :many
SELECT
  COALESCE(h.school_id, f.school_id)::text AS school_id,
  COALESCE(h.version, 0)::bigint AS version,
  g.built_at,
  COALESCE(f.reason, '')::text AS last_failure_reason,
  f.failed_at
FROM catalog.projection_heads h
LEFT JOIN catalog.projection_generations g ON g.version = h.version
FULL OUTER JOIN catalog.projection_failures f ON f.school_id = h.school_id
ORDER BY COALESCE(h.school_id, f.school_id)
LIMIT 1000;

-- name: GetProjectedSelectionCached :one
SELECT (CASE
  WHEN jsonb_array_length(data->'candidates') = 0 OR (data->'candidates'->0) ? 'natures'
  THEN data
END)::jsonb AS data
FROM catalog.projection_selections
WHERE version = $1 AND kind = $2;

-- name: ListDirectoryPhotos :many
SELECT
  o.id,
  COALESCE(saved.page_visibility, 'visible')::text AS page_visibility,
  COALESCE(td.verified_homepage, false)::boolean AS independent,
  COALESCE(saved.rules, '[]'::jsonb)::jsonb AS rules,
  (s.site_id IS NOT NULL)::boolean AS matched,
  COALESCE(p.photo_id, '')::text AS source_photo_id,
  COALESCE(approved.photo_id, '')::text AS approved_photo_id
FROM catalog.objects o
LEFT JOIN catalog.teacher_homepage_controls saved ON saved.school_id = o.school_id AND saved.teacher_id = o.id
LEFT JOIN catalog.teacher_homepage_override_photos approved ON approved.school_id = o.school_id AND approved.teacher_id = o.id
LEFT JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
LEFT JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
LEFT JOIN catalog.teacher_homepage_photos p ON p.school_id = s.school_id AND p.site_id = s.site_id AND p.photo_id = s.photo_id
WHERE o.school_id = $1 AND o.id = ANY($2::text[]) AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: ListDirectoryViews :many
SELECT target_id, sum(first_count)::bigint AS total_views
FROM catalog.activity_buckets
WHERE school_id = $1 AND kind = $2 AND visible
GROUP BY target_id
LIMIT 100001;

-- name: IsBroadCourseCategory :one
SELECT EXISTS(
  SELECT 1 FROM catalog.objects
  WHERE kind = 'class' AND category_id <> '' AND category_id = $1 AND ($2::text = '' OR school_id = $2::text)
  OFFSET 4096
)::boolean AS broad;

-- name: LookupObjectsMaintenance :many
SELECT item FROM (
  SELECT
    requested.id AS sort_id,
    ((catalog.public_object(o.data->'object') || catalog.address_field(o.id))
      || CASE WHEN o.kind = 'term' THEN jsonb_build_object('term_order_key', COALESCE(tr.sort_key, 0)) ELSE '{}'::jsonb END
      || CASE WHEN o.id <> requested.id THEN jsonb_build_object('id', requested.id, 'canonical_id', o.id) ELSE '{}'::jsonb END)::jsonb AS item
  FROM unnest($1::text[]) requested(id)
  JOIN catalog.objects o ON o.id = catalog.canonical(requested.id)
  LEFT JOIN catalog.term_orders tr ON tr.id = o.id AND tr.school_id = o.school_id
  WHERE $2::boolean = false OR o.kind <> 'teacher' OR EXISTS(
    SELECT 1 FROM catalog.teacher_directory td
    WHERE td.teacher_id = o.id AND td.school_id = o.school_id
      AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
  )
  UNION ALL
  SELECT
    requested.id AS sort_id,
    (o.data || catalog.address_field(o.id)
      || CASE WHEN o.id <> requested.id THEN jsonb_build_object('id', requested.id, 'canonical_id', o.id) ELSE '{}'::jsonb END)::jsonb AS item
  FROM catalog.projection_heads h
  CROSS JOIN unnest($1::text[]) requested(id)
  LEFT JOIN catalog.projection_aliases a ON a.version = h.version AND a.alias_id = requested.id
  JOIN catalog.projection_objects o ON o.version = h.version AND o.id = COALESCE(a.canonical_id, requested.id)
  WHERE NOT EXISTS(SELECT 1 FROM catalog.objects src WHERE src.id = catalog.canonical(requested.id))
    AND NOT EXISTS(SELECT 1 FROM catalog.objects src WHERE src.id = o.id)
) combined
ORDER BY sort_id;

-- name: LookupObjectsSource :many
SELECT (
  (catalog.public_object(o.data->'object') || catalog.address_field(o.id))
  || CASE WHEN o.kind = 'term' THEN jsonb_build_object('term_order_key', COALESCE(tr.sort_key, 0)) ELSE '{}'::jsonb END
  || CASE WHEN o.id <> requested.id THEN jsonb_build_object('id', requested.id, 'canonical_id', o.id) ELSE '{}'::jsonb END
)::jsonb AS data
FROM unnest($1::text[]) requested(id)
JOIN catalog.objects o ON o.id = catalog.canonical(requested.id)
LEFT JOIN catalog.term_orders tr ON tr.id = o.id AND tr.school_id = o.school_id
WHERE $2::boolean = false OR o.kind <> 'teacher' OR EXISTS(
  SELECT 1 FROM catalog.teacher_directory td
  WHERE td.teacher_id = o.id AND td.school_id = o.school_id
    AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
)
ORDER BY requested.id;

-- name: ObjectExistsCanonical :one
SELECT EXISTS(SELECT 1 FROM catalog.objects WHERE id = catalog.canonical($1::text))::boolean AS exists;

-- name: GetSummaryCourseCounts :one
WITH course_ids AS (
  SELECT $1::text AS id UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = $1::text
)
SELECT
  count(DISTINCT catalog.canonical(tc.course_id))::bigint AS course_count,
  count(DISTINCT CASE
    WHEN $2::boolean = false THEN catalog.canonical(a.teacher_id)
    WHEN EXISTS(
      SELECT 1 FROM catalog.objects teacher
      WHERE teacher.id = catalog.canonical(a.teacher_id)
        AND EXISTS(
          SELECT 1 FROM catalog.teacher_directory td
          WHERE td.teacher_id = teacher.id AND td.school_id = teacher.school_id
            AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = teacher.name AND td.matched_department_id = teacher.department_id))))
        )
    ) THEN catalog.canonical(a.teacher_id)
  END)::bigint AS teacher_count,
  count(DISTINCT catalog.canonical(tc.id))::bigint AS offering_count
FROM catalog.objects tc
LEFT JOIN catalog.objects cl ON cl.term_course_id = tc.id AND cl.kind = 'class'
LEFT JOIN catalog.objects a ON a.class_id = cl.id AND a.kind = 'assignment'
WHERE tc.kind = 'term_course' AND tc.course_id IN (SELECT id FROM course_ids);

-- name: GetSummaryTeacherCounts :one
WITH teacher_ids AS (
  SELECT $1::text AS id UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = $1::text
)
SELECT
  count(DISTINCT catalog.canonical(tc.course_id))::bigint AS course_count,
  count(DISTINCT CASE
    WHEN $2::boolean = false THEN catalog.canonical(a.teacher_id)
    WHEN EXISTS(
      SELECT 1 FROM catalog.objects teacher
      WHERE teacher.id = catalog.canonical(a.teacher_id)
        AND EXISTS(
          SELECT 1 FROM catalog.teacher_directory td
          WHERE td.teacher_id = teacher.id AND td.school_id = teacher.school_id
            AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = teacher.name AND td.matched_department_id = teacher.department_id))))
        )
    ) THEN catalog.canonical(a.teacher_id)
  END)::bigint AS teacher_count,
  count(DISTINCT catalog.canonical(tc.id))::bigint AS offering_count
FROM catalog.objects a
JOIN catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'
JOIN catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'
WHERE a.kind = 'assignment' AND a.teacher_id IN (SELECT id FROM teacher_ids);

-- name: ListSummaryClassifications :many
WITH course_ids AS (
  SELECT $1::text AS id UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = $1::text
), related AS (
  SELECT category_id, nature_id FROM catalog.objects WHERE id IN (SELECT id FROM course_ids)
  UNION
  SELECT tc.category_id, tc.nature_id FROM catalog.objects tc WHERE tc.kind = 'term_course' AND tc.course_id IN (SELECT id FROM course_ids)
  UNION
  SELECT cl.category_id, cl.nature_id FROM catalog.objects cl JOIN catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'
  WHERE cl.kind = 'class' AND tc.course_id IN (SELECT id FROM course_ids)
), identifiers AS (
  SELECT category_id AS id, 'category' AS kind FROM related
  UNION
  SELECT nature_id AS id, 'nature' AS kind FROM related
)
SELECT (o.data->'object')::jsonb AS data
FROM identifiers r
JOIN catalog.objects o ON o.id = r.id AND o.kind = r.kind
ORDER BY o.id
LIMIT 1001;

-- name: ListSummaryCourseTeachers :many
WITH course_ids AS (
  SELECT $1::text AS id UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = $1::text
), teacher_ids AS (
  SELECT DISTINCT catalog.canonical(a.teacher_id) AS id
  FROM catalog.objects tc
  JOIN catalog.objects cl ON cl.term_course_id = tc.id AND cl.kind = 'class'
  JOIN catalog.objects a ON a.class_id = cl.id AND a.kind = 'assignment'
  WHERE tc.kind = 'term_course' AND tc.course_id IN (SELECT id FROM course_ids)
)
SELECT (jsonb_build_object('id', teacher.id, 'canonical_id', teacher.id, 'kind', 'teacher', 'name', teacher.name) || catalog.address_field(teacher.id))::jsonb AS data
FROM teacher_ids r
JOIN catalog.objects teacher ON teacher.id = r.id AND teacher.kind = 'teacher'
WHERE NOT COALESCE((teacher.data->'object'->>'inactive')::boolean, false)
  AND (
    $2::boolean = false
    OR EXISTS(
      SELECT 1 FROM catalog.teacher_directory td
      WHERE td.teacher_id = teacher.id AND td.school_id = teacher.school_id
        AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = teacher.name AND td.matched_department_id = teacher.department_id))))
    )
  )
ORDER BY teacher.id
LIMIT 20;

-- name: ListSummaryTeacherCourses :many
WITH teacher_ids AS (
  SELECT $1::text AS id UNION SELECT alias_id FROM catalog.redirects WHERE canonical_id = $1::text
), course_ids AS (
  SELECT DISTINCT catalog.canonical(tc.course_id) AS id
  FROM catalog.objects a
  JOIN catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'
  JOIN catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'
  WHERE a.kind = 'assignment' AND a.teacher_id IN (SELECT id FROM teacher_ids)
)
SELECT (jsonb_build_object('id', course.id, 'canonical_id', course.id, 'kind', 'course', 'name', course.name) || catalog.address_field(course.id))::jsonb AS data
FROM course_ids r
JOIN catalog.objects course ON course.id = r.id AND course.kind = 'course'
WHERE NOT COALESCE((course.data->'object'->>'inactive')::boolean, false)
ORDER BY course.id
LIMIT 20;

-- name: ListOwnScheduleMeetings :many
WITH owned AS MATERIALIZED (
  SELECT en.id, en.school_id, catalog.canonical(COALESCE(en.data->>'class_id', '')) AS class_id
  FROM catalog.enrollments en
  JOIN catalog.term_orders tr ON tr.id = catalog.canonical(en.term_id) AND tr.school_id = en.school_id
  WHERE en.subject = $1 AND en.id = ANY($2::text[]) AND en.active AND en.school_id = $4 AND tr.sort_key BETWEEN $6::integer AND $5::integer
), class_keys AS MATERIALIZED (
  SELECT id, school_id, class_id FROM owned WHERE class_id <> ''
  UNION
  SELECT en.id, en.school_id, r.alias_id FROM owned en JOIN catalog.redirects r ON r.canonical_id = en.class_id
), class_ids AS MATERIALIZED (
  SELECT DISTINCT class_id FROM class_keys
), meetings AS MATERIALIZED (
  SELECT o.id, o.class_id, o.school_id, o.data
  FROM catalog.objects o
  WHERE o.kind = 'schedule' AND o.class_id = ANY(ARRAY(SELECT class_id FROM class_ids))
    AND EXISTS(SELECT 1 FROM class_keys en WHERE en.class_id = o.class_id AND en.school_id = o.school_id)
    AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  LIMIT $3
)
SELECT jsonb_build_object(
  'EnrollmentID', en.id,
  'Meeting', jsonb_build_object(
    'id', o.id,
    'time_text', COALESCE(o.data->'object'->>'time_text', ''),
    'location', COALESCE(o.data->'object'->>'location', ''),
    'schedule_time', o.data->'object'->'schedule_time'
  )
)::jsonb AS data
FROM class_keys en
JOIN meetings o ON o.class_id = en.class_id AND o.school_id = en.school_id
ORDER BY en.id, o.id
LIMIT $3;

-- name: DeleteExcludedProjectionCourses :one
WITH excluded AS MATERIALIZED (
  SELECT co.id FROM catalog.projection_objects co
  WHERE co.version = $1 AND co.kind = 'course'
    AND (lower(btrim(co.name)) = ANY($2::text[]) OR co.id IN (
      SELECT CASE WHEN v.kind = 'course' THEN v.id ELSE v.course_id END
      FROM catalog.projection_objects v
      JOIN catalog.projection_objects ca ON ca.version = v.version AND ca.id = v.category_id AND ca.kind = 'category'
      WHERE v.version = $1 AND lower(btrim(ca.name)) = ANY($3::text[])
    ))
), removed AS (
  DELETE FROM catalog.projection_objects o
  WHERE o.version = $1 AND (o.id IN (SELECT id FROM excluded) OR o.course_id IN (SELECT id FROM excluded))
  RETURNING kind
)
SELECT count(*) FILTER(WHERE kind = 'course')::bigint AS excluded_courses FROM removed;

-- name: InsertProjectionCategoryObject :exec
INSERT INTO catalog.projection_objects(version, id, school_id, kind, name, data)
VALUES($1, $2, $3, 'category', $4, $5::jsonb);

-- name: ListProjectionCategories :many
SELECT data FROM catalog.projection_objects WHERE version = $1 AND kind = 'category' ORDER BY id LIMIT 1001;

-- name: RemapProjectionCategories :exec
UPDATE catalog.projection_objects o
SET category_id = m.value, category_remapped = (o.kind = 'class'), data = o.data || jsonb_build_object('category_id', m.value)
FROM jsonb_each_text($2::jsonb) m
WHERE o.version = $1 AND o.category_id = m.key;

-- name: InsertProjectionAliasesFromMap :exec
INSERT INTO catalog.projection_aliases(version, alias_id, canonical_id)
SELECT $1, key, value FROM jsonb_each_text($2::jsonb);

-- name: GetProjectionCategoryIDByName :one
SELECT id FROM catalog.projection_objects
WHERE version = $1 AND kind = 'category' AND lower(btrim(name)) = $2::text
ORDER BY id
LIMIT 1;

-- name: GetSportsProjectionCounts :one
SELECT
  (SELECT count(*) FROM catalog.projection_sports_sources s WHERE s.version = $1)::bigint AS source_courses,
  (SELECT count(*) FROM catalog.projection_objects o WHERE o.version = $1 AND o.kind = 'course' AND o.data->>'course_type' = 'sports_project')::bigint AS projects,
  (SELECT count(*) FROM catalog.projection_sports_classes c1 WHERE c1.version = $1)::bigint AS classes,
  (SELECT count(*) FROM catalog.projection_sports_classes c2 WHERE c2.version = $1 AND c2.reason <> '')::bigint AS unresolved;

-- name: GetSportsUnresolvedReasons :one
SELECT COALESCE(jsonb_object_agg(reason, n), '{}'::jsonb)::jsonb AS reasons
FROM (SELECT c.reason, count(*) AS n FROM catalog.projection_sports_classes c WHERE c.version = $1 AND c.reason <> '' GROUP BY c.reason) x;

-- name: CheckProjectionImportPermitted :one
SELECT (CASE WHEN $2::text = '' THEN
  NOT EXISTS(SELECT 1 FROM catalog.projection_imports pi1 WHERE pi1.school_id = $1 AND pi1.state <> 'complete')
  ELSE EXISTS(SELECT 1 FROM catalog.projection_imports pi2 WHERE pi2.school_id = $1 AND pi2.attempt_id = $2::text AND pi2.state = 'running' AND pi2.deadline > clock_timestamp())
END)::boolean AS permitted;

-- name: GetDirectoryProjectionReport :one
SELECT g.report
FROM catalog.projection_heads h
JOIN catalog.projection_generations g ON g.version = h.version
WHERE h.school_id = $1;

-- name: GetCompletedDirectoryImport :one
SELECT g.report
FROM catalog.projection_imports i
JOIN catalog.projection_heads h ON h.school_id = i.school_id
JOIN catalog.projection_generations g ON g.version = h.version
JOIN catalog.directory_revision r ON r.singleton AND r.revision = g.source_revision
WHERE i.school_id = $1 AND i.batch = $2 AND i.state = 'complete';

-- name: UpsertProjectionImportRunning :execrows
INSERT INTO catalog.projection_imports(school_id, batch, attempt_id, state, started_at, updated_at, deadline)
VALUES($1, $2, $5, 'running', $3, $3, $4)
ON CONFLICT(school_id) DO UPDATE SET
  batch = excluded.batch,
  attempt_id = excluded.attempt_id,
  state = 'running',
  started_at = excluded.started_at,
  updated_at = excluded.updated_at,
  deadline = excluded.deadline
WHERE catalog.projection_imports.state <> 'running' OR catalog.projection_imports.deadline <= $3;

-- name: UpdateProjectionImportFinished :execrows
UPDATE catalog.projection_imports
SET state = $3, updated_at = $4
WHERE school_id = $1 AND attempt_id = $2 AND state = 'running' AND ($3 <> 'complete' OR deadline > $4);

-- name: CountValidTermOrderObjects :one
SELECT count(*)::bigint
FROM jsonb_array_elements($1::jsonb) item
JOIN catalog.objects o ON o.id = item->>'id' AND o.school_id = $2 AND o.kind = 'term';

-- name: UpsertTermOrder :exec
INSERT INTO catalog.term_orders(school_id, id, sort_key, data)
VALUES($1, $2, $3, $4)
ON CONFLICT(id) DO UPDATE SET
  sort_key = excluded.sort_key,
  data = excluded.data
WHERE catalog.term_orders.data IS DISTINCT FROM excluded.data;

-- name: GetProjectionHeadVersion :one
SELECT version FROM catalog.projection_heads WHERE school_id = $1;

-- name: HasProjectionHead :one
SELECT EXISTS(SELECT 1 FROM catalog.projection_heads WHERE school_id = $1)::boolean AS exists;

-- name: UpsertProjectionFailure :exec
INSERT INTO catalog.projection_failures(school_id, failed_at, reason)
VALUES($1, now(), $2)
ON CONFLICT(school_id) DO UPDATE SET
  failed_at = excluded.failed_at,
  reason = excluded.reason;

-- name: SetProjectionBuildTimeouts :exec
SET LOCAL statement_timeout = '100s';

-- name: SetLockTimeout10s :exec
SET LOCAL lock_timeout = '10s';

-- name: SetLockTimeout1s :exec
SET LOCAL lock_timeout = '1s';

-- name: HasActiveSchoolObject :one
SELECT EXISTS(
  SELECT 1 FROM catalog.objects
  WHERE id = $1 AND school_id = $1 AND kind = 'school' AND NOT COALESCE((data->'object'->>'inactive')::boolean, false)
)::boolean AS exists;

-- name: GetProjectionHeadPolicy :one
SELECT policy FROM catalog.projection_heads WHERE school_id = $1;

-- name: InsertMissingTermOrders :exec
INSERT INTO catalog.term_orders(school_id, id, sort_key, data)
SELECT o.school_id, o.id, 0, jsonb_build_object('id', o.id, 'year', 0, 'season', '', 'reason', 'missing_term_order')
FROM catalog.objects o
WHERE o.school_id = $1 AND o.kind = 'term'
ON CONFLICT(id) DO NOTHING;

-- name: NextProjectionVersion :one
SELECT GREATEST($1::bigint, COALESCE(max(version), 0) + 1)::bigint AS version FROM catalog.projection_generations;

-- name: InsertProjectionGeneration :exec
INSERT INTO catalog.projection_generations(version, school_id, policy, source_revision, built_at, format_version, build_step, build_base)
SELECT $1, $2, $3::jsonb, revision, $4, $5, $6, $7
FROM catalog.directory_revision
WHERE singleton;

-- name: RankProjectionDepartments :exec
SELECT catalog.rank_projection_departments($1::bigint);

-- name: AnalyzeDirectoryProjection :exec
SELECT catalog.analyze_directory_projection();

-- name: DeleteHiddenCategoryProjectionOptions :exec
DELETE FROM catalog.projection_options
WHERE version = $1 AND owner_kind = 'course' AND kind = 'category' AND lower(btrim(name)) = ANY($2::text[]);

-- name: CheckProjectionSelectionsValid :one
SELECT (count(*) = 2 AND bool_and(octet_length(data::text) <= 33554432))::boolean AS valid
FROM catalog.projection_selections
WHERE version = $1;

-- name: InsertProjectionSelection :exec
INSERT INTO catalog.projection_selections(version, kind, data) VALUES($1, $2, $3);

-- name: InsertInitialProjectionTombstones :exec
INSERT INTO catalog.projection_documents(version, id, data)
SELECT $2, latest.id,
  latest.data || jsonb_build_object('revision', $2::bigint, 'title', '', 'visible', false, 'code', '', 'aliases', '[]'::jsonb, 'english_name', '', 'former_codes', '[]'::jsonb, 'former_names', '[]'::jsonb, 'at', g.built_at)
FROM (SELECT DISTINCT ON (h.id) h.id, h.data FROM catalog.discovery_history h JOIN catalog.objects o ON o.id = h.id WHERE o.school_id = $1 ORDER BY h.id, h.revision DESC) latest
JOIN catalog.projection_generations g ON g.version = $2
WHERE NOT EXISTS(SELECT 1 FROM catalog.projection_heads ph WHERE ph.school_id = $1)
  AND EXISTS(SELECT 1 FROM catalog.outbox_events e WHERE e.topic = 'catalog.discovery.v1' AND e.aggregate_id = latest.id AND (e.payload->'data'->>'visible')::boolean)
  AND (latest.data->>'visible')::boolean
  AND NOT EXISTS(SELECT 1 FROM catalog.projection_documents n WHERE n.version = $2 AND n.id = latest.id);

-- name: GetProjectionPrepareCounts :one
SELECT
  (SELECT count(*) FROM catalog.projection_relations pr WHERE pr.version = $1)::bigint AS relations,
  (SELECT count(*) FROM catalog.projection_teaching_history pth WHERE pth.version = $1)::bigint AS teaching_history,
  (SELECT count(*) FROM catalog.projection_summaries ps WHERE ps.version = $1)::bigint AS summaries,
  (SELECT count(*) FROM catalog.projection_documents pd WHERE pd.version = $1)::bigint AS documents,
  (SELECT count(*) FROM catalog.projection_aliases pa WHERE pa.version = $1)::bigint AS aliases,
  (SELECT count(*) FROM catalog.projection_selections pse WHERE pse.version = $1)::bigint AS selections;

-- name: GetProjectionSelectionBytes :one
SELECT COALESCE(sum(pg_column_size(s)), 0)::bigint AS bytes FROM catalog.projection_selections s WHERE version = $1;

-- name: GetProjectionStorageBytes :one
SELECT COALESCE(sum(pg_total_relation_size(('catalog.' || name)::regclass)), 0)::bigint AS bytes
FROM unnest(ARRAY['projection_generations', 'projection_heads', 'projection_objects', 'projection_sports_sources', 'projection_sports_classes', 'projection_variants', 'projection_relations', 'projection_teaching_history', 'projection_options', 'projection_aliases', 'projection_summaries', 'projection_documents', 'projection_selections']) name;

-- name: DeleteOldProjectionGenerations :exec
DELETE FROM catalog.projection_generations pg
WHERE pg.school_id = $1 AND pg.build_step IS NULL
  AND pg.version <> $2
  AND pg.version NOT IN (SELECT ph.version FROM catalog.projection_heads ph WHERE ph.school_id = $1);

-- name: UpsertProjectionHead :exec
INSERT INTO catalog.projection_heads(school_id, version, policy)
VALUES($1, $2, $3::jsonb)
ON CONFLICT(school_id) DO UPDATE SET version = excluded.version, policy = excluded.policy;

-- name: DeleteProjectionFailure :exec
DELETE FROM catalog.projection_failures WHERE school_id = $1;

-- name: FinishProjectionGenerationReport :exec
UPDATE catalog.projection_generations SET report = $2, build_step = NULL WHERE version = $1;

-- name: GetProjectionObjectValidationStats :one
SELECT
  count(*)::bigint AS objects,
  count(*) FILTER(WHERE kind = 'course' AND visible)::bigint AS courses,
  count(*) FILTER(WHERE kind = 'teacher' AND visible)::bigint AS teachers,
  count(*) FILTER(WHERE kind = 'teacher' AND teaching)::bigint AS teaching,
  count(*) FILTER(WHERE kind = 'teacher' AND official)::bigint AS official,
  count(*) FILTER(WHERE kind = 'teacher' AND teaching AND official)::bigint AS both_marks,
  COALESCE(sum(pg_column_size(o)), 0)::bigint AS bytes
FROM catalog.projection_objects o
WHERE version = $1;

-- name: GetProjectionExtraBytes :one
SELECT COALESCE(sum(bytes), 0)::bigint AS bytes FROM (
  SELECT pg_column_size(v1) AS bytes FROM catalog.projection_variants v1 WHERE v1.version = $1
  UNION ALL SELECT pg_column_size(v2) FROM catalog.projection_relations v2 WHERE v2.version = $1
  UNION ALL SELECT pg_column_size(v3) FROM catalog.projection_teaching_history v3 WHERE v3.version = $1
  UNION ALL SELECT pg_column_size(v4) FROM catalog.projection_options v4 WHERE v4.version = $1
  UNION ALL SELECT pg_column_size(v5) FROM catalog.projection_aliases v5 WHERE v5.version = $1
  UNION ALL SELECT pg_column_size(v6) FROM catalog.projection_summaries v6 WHERE v6.version = $1
  UNION ALL SELECT pg_column_size(v7) FROM catalog.projection_documents v7 WHERE v7.version = $1
  UNION ALL SELECT pg_column_size(v8) FROM catalog.projection_sports_sources v8 WHERE v8.version = $1
  UNION ALL SELECT pg_column_size(v9) FROM catalog.projection_sports_classes v9 WHERE v9.version = $1
) sizes;

-- name: GetProjectionValidationCounts :one
SELECT
  (SELECT count(*) FROM catalog.projection_variants pv WHERE pv.version = $1)::bigint AS variants,
  (SELECT count(*) FROM catalog.projection_options po WHERE po.version = $1)::bigint AS options,
  (SELECT count(*) FROM catalog.objects o LEFT JOIN catalog.term_orders tr ON tr.id = o.id AND tr.school_id = o.school_id
    WHERE o.school_id = $2 AND o.kind = 'term' AND COALESCE(tr.sort_key, 0) = 0)::bigint AS invalid_terms;

-- name: CheckProjectionInvariants :one
SELECT (
  NOT EXISTS(
    SELECT 1 FROM catalog.projection_objects o
    WHERE o.version = $1 AND o.visible AND (
      (o.kind = 'course' AND NOT EXISTS(SELECT 1 FROM catalog.projection_variants v WHERE v.version = $1 AND v.course_id = o.id AND v.offering_id <> ''))
      OR (o.kind = 'teacher' AND NOT (o.teaching OR o.official OR o.verified_homepage))
    )
  )
  AND NOT EXISTS(SELECT 1 FROM catalog.projection_variants v WHERE v.version = $1 AND v.offering_id <> '' AND v.term_key < $2::integer)
)::boolean AS valid;

-- name: CarryForwardUnchangedProjectionDocuments :exec
UPDATE catalog.projection_documents n
SET data = old.data
FROM catalog.projection_heads h
JOIN catalog.projection_documents old ON old.version = h.version
WHERE h.school_id = $1 AND n.version = $2 AND n.id = old.id
  AND (n.data - 'revision' - 'at') = (old.data - 'revision' - 'at');

-- name: ListChangedProjectionDocuments :many
SELECT data FROM catalog.projection_documents
WHERE version = $1 AND (data->>'revision')::bigint = $1 AND id > $2
ORDER BY id
LIMIT 500;

-- name: LockOutboxShared :exec
SELECT pg_advisory_xact_lock_shared(hashtextextended('catalog:outbox-bulk', 0));

-- name: LockOutboxExclusive :exec
SELECT pg_advisory_xact_lock(hashtextextended('catalog:outbox-bulk', 0));

-- name: EnqueueOutboxEventsBatch :exec
INSERT INTO catalog.outbox_events(topic, aggregate_id, revision, payload)
SELECT
  item->>'type',
  item->>'subject',
  (item->'data'->>'revision')::bigint,
  item
FROM jsonb_array_elements($1::jsonb) AS item;

-- name: GetProjectionVersionWithRevocations :one
SELECT
  h.version,
  COALESCE((EXTRACT(EPOCH FROM p.updated_at) * 1000000)::bigint, 0)::bigint AS pending_revision
FROM catalog.projection_heads h
LEFT JOIN catalog.projection_pending p ON p.school_id = h.school_id
  AND cardinality(p.homepage_revoked_ids) + cardinality(p.verified_teachers_unavailable_ids) > 0
WHERE h.school_id = $1;

-- name: GetProjectedObject :one
SELECT (
  o.data || catalog.address_field(o.id)
  || CASE WHEN o.id <> $1::text THEN jsonb_build_object('id', $1::text, 'canonical_id', o.id) ELSE '{}'::jsonb END
)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_objects o ON o.version = h.version
WHERE o.id = COALESCE((SELECT canonical_id FROM catalog.projection_aliases a WHERE a.version = h.version AND a.alias_id = $1::text), $1::text)
  AND o.visible
  AND (o.kind <> 'teacher' OR (
    (o.teaching OR o.id NOT IN (SELECT unnest(homepage_revoked_ids) FROM catalog.projection_pending WHERE cardinality(homepage_revoked_ids) > 0))
    AND o.id NOT IN (SELECT unnest(verified_teachers_unavailable_ids) FROM catalog.projection_pending WHERE cardinality(verified_teachers_unavailable_ids) > 0)
  ));

-- name: ListProjectedLookup :many
SELECT (
  o.data || catalog.address_field(o.id)
  || CASE WHEN o.id <> requested.id THEN jsonb_build_object('id', requested.id, 'canonical_id', o.id) ELSE '{}'::jsonb END
)::jsonb AS data
FROM catalog.projection_heads h
CROSS JOIN unnest($1::text[]) requested(id)
LEFT JOIN catalog.projection_aliases a ON a.version = h.version AND a.alias_id = requested.id
JOIN catalog.projection_objects o ON o.version = h.version AND o.id = COALESCE(a.canonical_id, requested.id)
WHERE o.visible
  AND (
    $2::boolean = false
    OR o.kind <> 'teacher'
    OR (
      (o.teaching OR o.id NOT IN (SELECT unnest(homepage_revoked_ids) FROM catalog.projection_pending WHERE cardinality(homepage_revoked_ids) > 0))
      AND o.id NOT IN (SELECT unnest(verified_teachers_unavailable_ids) FROM catalog.projection_pending WHERE cardinality(verified_teachers_unavailable_ids) > 0)
    )
  )
ORDER BY requested.id;

-- name: GetProjectedSummary :one
SELECT (
  s.data
  || jsonb_build_object('courses', catalog.address_refs(s.data->'courses'), 'teachers', catalog.address_refs(s.data->'teachers'))
  || jsonb_build_object('object', (s.data->'object') || catalog.address_field(s.id) || CASE WHEN s.id <> $2::text THEN jsonb_build_object('id', $2::text, 'canonical_id', s.id) ELSE '{}'::jsonb END)
)::jsonb AS data
FROM catalog.projection_heads h
LEFT JOIN catalog.projection_aliases a ON a.version = h.version AND a.alias_id = $2::text
JOIN catalog.projection_summaries s ON s.version = h.version AND s.id = COALESCE(a.canonical_id, $2::text)
WHERE h.school_id = $1;

-- name: GetProjectedMarks :one
SELECT (g.report->'marks')::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_generations g ON g.version = h.version
WHERE h.school_id = $1;

-- name: GetProjectedFilterOptions :one
SELECT jsonb_build_object(
  'kind', $2::text,
  'total', (g.report->>CASE WHEN $2::text = 'course' THEN 'courses' ELSE 'teachers' END)::bigint,
  'departments', COALESCE((
    SELECT jsonb_agg(jsonb_build_object('id', opt.id, 'name', opt.name, 'count', opt.count) ORDER BY d.department_sort_order NULLS LAST, d.name COLLATE "C", d.id)
    FROM catalog.projection_options opt
    JOIN catalog.projection_objects d ON d.version = opt.version AND d.id = opt.id AND d.kind = 'department'
    WHERE opt.version = h.version AND opt.owner_kind = $2::text AND opt.kind = 'department'
  ), '[]'::jsonb),
  'categories', COALESCE((
    SELECT jsonb_agg(jsonb_build_object('id', id, 'name', name, 'count', count) ORDER BY name COLLATE "C", id)
    FROM catalog.projection_options
    WHERE version = h.version AND owner_kind = $2::text AND kind = 'category'
  ), '[]'::jsonb),
  'natures', COALESCE((
    SELECT jsonb_agg(jsonb_build_object('id', id, 'name', name, 'count', count) ORDER BY name COLLATE "C", id)
    FROM catalog.projection_options
    WHERE version = h.version AND owner_kind = $2::text AND kind = 'nature'
  ), '[]'::jsonb)
)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_generations g ON g.version = h.version
WHERE h.school_id = $1;

-- name: ListProjectionHeadVersions :many
SELECT version FROM catalog.projection_heads ORDER BY school_id LIMIT 1001;

-- name: CountCompleteProjectionGenerations :one
SELECT count(*)::bigint FROM catalog.projection_generations WHERE build_step IS NULL AND version = ANY($1::bigint[]);

-- name: ListProjectionDocumentsPage :many
SELECT data FROM catalog.projection_documents
WHERE version = ANY($1::bigint[]) AND id COLLATE "C" > $2::text COLLATE "C"
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: GetProjectionInput :one
SELECT
  COALESCE(h.version, 0)::bigint AS head,
  COALESCE(g.format_version, 0)::integer AS format_version,
  COALESCE(h.policy, '{}'::jsonb)::jsonb AS policy,
  r.revision,
  EXISTS(SELECT FROM catalog.projection_imports i WHERE i.school_id = o.id AND i.state <> 'complete')::boolean AS fenced
FROM catalog.objects o
CROSS JOIN catalog.directory_revision r
LEFT JOIN catalog.projection_heads h ON h.school_id = o.id
LEFT JOIN catalog.projection_generations g ON g.version = h.version
WHERE r.singleton AND o.id = $1 AND o.school_id = $1 AND o.kind = 'school'
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: TryAdvisoryLock :one
SELECT pg_try_advisory_xact_lock(hashtextextended($1::text, 0))::boolean AS locked;

-- name: DeleteDraftProjectionGenerationsBySchool :exec
DELETE FROM catalog.projection_generations WHERE school_id = $1 AND build_step IS NOT NULL;

-- name: DeleteDraftProjectionGenerationByVersion :exec
DELETE FROM catalog.projection_generations WHERE version = $1 AND build_step IS NOT NULL;

-- name: GetDraftProjectionGeneration :one
SELECT version, build_base, source_revision, format_version, build_step, report, policy
FROM catalog.projection_generations
WHERE school_id = $1 AND build_step IS NOT NULL;

-- name: UpdateProjectionGenerationReport :exec
UPDATE catalog.projection_generations SET report = $2 WHERE version = $1;

-- name: UpdateProjectionGenerationStepReport :exec
UPDATE catalog.projection_generations SET build_step = $2, report = $3 WHERE version = $1;

-- name: CheckConfiguredProjectionCurrent :one
SELECT (
  EXISTS(SELECT FROM catalog.projection_heads h JOIN catalog.projection_generations g ON g.version = h.version WHERE h.school_id = $1 AND g.format_version = $2)
  AND NOT EXISTS(SELECT FROM catalog.projection_generations WHERE school_id = $1 AND build_step IS NOT NULL)
)::boolean AS current;

-- name: SetTxRepeatableRead :exec
SET TRANSACTION ISOLATION LEVEL REPEATABLE READ;

-- name: GetActiveProjectionRebuildRun :one
SELECT data FROM catalog.projection_rebuild_runs WHERE school_id = $1 AND status IN ('queued', 'running') LIMIT 1;

-- name: UpdateProjectionRebuildRun :exec
UPDATE catalog.projection_rebuild_runs SET status = $2, data = $3 WHERE id = $1;

-- name: HasExpiredProjectionRebuildRun :one
SELECT EXISTS(
  SELECT 1 FROM catalog.projection_rebuild_runs
  WHERE school_id = $1 AND status IN ('queued', 'running') AND (data->>'deadline_at')::timestamptz <= $2::timestamptz
)::boolean AS expired;

-- name: GetProjectionGenerationSourceRevision :one
SELECT source_revision FROM catalog.projection_generations WHERE version = $1;

-- name: GetProjectionFailure :one
SELECT reason, failed_at FROM catalog.projection_failures WHERE school_id = $1;

-- name: GetLatestProjectionRebuildRun :one
SELECT data FROM catalog.projection_rebuild_runs WHERE school_id = $1 ORDER BY position DESC LIMIT 1;

-- name: HasPendingProjectionRebuild :one
SELECT (
  EXISTS(SELECT 1 FROM catalog.projection_generations pg WHERE pg.school_id = $1 AND pg.build_step IS NOT NULL)
  OR EXISTS(SELECT 1 FROM catalog.projection_pending pp WHERE pp.school_id = $1)
  OR EXISTS(SELECT 1 FROM catalog.projection_rebuild_runs prr WHERE prr.school_id = $1 AND prr.status IN ('queued', 'running'))
)::boolean AS pending;

-- name: GetProjectionRebuildRunByID :one
SELECT data, policy_digest FROM catalog.projection_rebuild_runs WHERE id = $1;

-- name: HasProjectionImportFenced :one
SELECT EXISTS(SELECT 1 FROM catalog.projection_imports WHERE school_id = $1 AND state <> 'complete')::boolean AS fenced;

-- name: IsProjectionRebuildQueueFull :one
SELECT EXISTS(SELECT 1 FROM catalog.projection_rebuild_runs OFFSET 9999)::boolean AS full;

-- name: InsertProjectionRebuildRun :exec
INSERT INTO catalog.projection_rebuild_runs(id, school_id, status, requested_at, policy_digest, data)
VALUES($1, $2, $3, $4, $5, $6);

-- name: NotifyChannelPayload :exec
SELECT pg_notify($1::text, $2::text);

-- name: GetPendingProjectionUpdatedAt :one
SELECT updated_at FROM catalog.projection_pending WHERE school_id = $1;

-- name: ClearPendingProjection :exec
DELETE FROM catalog.projection_pending WHERE school_id = $1 AND updated_at <= $2;

-- name: UpsertProjectionPending :exec
INSERT INTO catalog.projection_pending(school_id, requested_at, updated_at)
VALUES($1, clock_timestamp(), clock_timestamp())
ON CONFLICT(school_id) DO UPDATE SET
  updated_at = GREATEST(excluded.updated_at, catalog.projection_pending.updated_at + interval '1 microsecond');
