-- name: GetEnrollment :one
SELECT data FROM catalog.enrollments WHERE id = $1;

-- name: ListActiveSourceEnrollments :many
SELECT en.data
FROM catalog.enrollments en
LEFT JOIN catalog.term_orders tr ON tr.id = catalog.canonical(en.term_id) AND tr.school_id = en.school_id
WHERE en.subject = $1 AND en.school_id = $2 AND en.data->>'source_id' = $3::text AND en.active
  AND ($5::integer = 0 OR tr.sort_key BETWEEN $6::integer AND $5::integer)
ORDER BY en.id
LIMIT $4;

-- name: DeleteOwnerEnrollments :many
WITH deleted AS (
  DELETE FROM catalog.enrollments WHERE subject = $1 RETURNING school_id, data->>'source_id' AS source_id
)
SELECT jsonb_build_object('school_id', school_id, 'source_id', source_id)::jsonb AS data
FROM deleted
WHERE source_id IS NOT NULL AND source_id <> ''
GROUP BY school_id, source_id;

-- name: DeleteOwnEnrollmentReplay :exec
SELECT catalog.delete_own_enrollment_replay($1::text);

-- name: UpsertEnrollment :exec
INSERT INTO catalog.enrollments(id, subject, school_id, course_id, term_id, active, data)
VALUES($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT(id) DO UPDATE SET
  course_id = excluded.course_id,
  term_id = excluded.term_id,
  active = excluded.active,
  data = excluded.data;

-- name: ListEnrollmentsRaw :many
WITH owned AS MATERIALIZED (
  SELECT e.id, e.school_id, e.course_id, e.term_id, e.data, tr.sort_key AS term_order_key
  FROM catalog.enrollments e
  JOIN catalog.term_orders tr ON tr.id = catalog.canonical(e.term_id) AND tr.school_id = e.school_id
  WHERE e.subject = $1 AND e.active AND e.school_id = $2 AND tr.sort_key BETWEEN $8::integer AND $7::integer
    AND ($3::text = '' OR catalog.canonical(e.course_id) = catalog.canonical($3::text))
    AND ($4::text = '' OR catalog.canonical(e.term_id) = catalog.canonical($4::text))
)
SELECT (owned.data || jsonb_build_object(
  'term_order_key', owned.term_order_key,
  'course_id', catalog.canonical(owned.course_id),
  'teacher_ids', (
    SELECT COALESCE(jsonb_agg(DISTINCT catalog.canonical(t.value)), '[]'::jsonb)
    FROM jsonb_array_elements_text(COALESCE(NULLIF(owned.data->'teacher_ids', 'null'::jsonb), '[]'::jsonb)) AS t(value)
  )
))::jsonb AS data
FROM owned
WHERE $5::text = ''
  OR owned.term_order_key < (SELECT o2.term_order_key FROM owned o2 WHERE o2.id = $5::text)
  OR (owned.term_order_key = (SELECT o3.term_order_key FROM owned o3 WHERE o3.id = $5::text) AND owned.id > $5::text)
ORDER BY owned.term_order_key DESC, owned.id
LIMIT $6;

-- name: ListEnrollmentsProjectedSports :many
WITH owned AS MATERIALIZED (
  SELECT e.id, e.school_id, e.course_id, e.term_id, e.data, tr.sort_key AS term_order_key
  FROM catalog.enrollments e
  JOIN catalog.term_orders tr ON tr.id = catalog.canonical(e.term_id) AND tr.school_id = e.school_id
  WHERE e.subject = $1 AND e.active AND e.school_id = $2 AND tr.sort_key BETWEEN $8::integer AND $7::integer
    AND ($3::text = '' OR catalog.canonical(e.course_id) = catalog.canonical($3::text))
    AND ($4::text = '' OR catalog.canonical(e.term_id) = catalog.canonical($4::text))
)
SELECT (owned.data || jsonb_build_object(
  'term_order_key', owned.term_order_key,
  'course_id', COALESCE(target.id, catalog.canonical(owned.course_id)),
  'teacher_ids', (
    SELECT COALESCE(jsonb_agg(DISTINCT catalog.canonical(t.value)), '[]'::jsonb)
    FROM jsonb_array_elements_text(COALESCE(NULLIF(owned.data->'teacher_ids', 'null'::jsonb), '[]'::jsonb)) AS t(value)
  )
))::jsonb AS data
FROM owned
LEFT JOIN catalog.projection_heads h ON h.school_id = owned.school_id
LEFT JOIN catalog.projection_sports_classes m ON m.version = h.version AND m.reason = ''
  AND m.class_id = catalog.canonical(owned.data->>'class_id')
  AND m.source_course_id = catalog.canonical(owned.course_id)
  AND m.term_id = catalog.canonical(owned.term_id)
LEFT JOIN catalog.projection_objects target ON target.version = h.version AND target.id = m.project_id AND target.kind = 'course' AND target.visible
WHERE $5::text = ''
  OR owned.term_order_key < (SELECT o2.term_order_key FROM owned o2 WHERE o2.id = $5::text)
  OR (owned.term_order_key = (SELECT o3.term_order_key FROM owned o3 WHERE o3.id = $5::text) AND owned.id > $5::text)
ORDER BY owned.term_order_key DESC, owned.id
LIMIT $6;

-- name: ListOwnedReferences :many
WITH owned AS MATERIALIZED (
  SELECT en.subject, en.school_id, en.course_id, en.term_id, en.data
  FROM catalog.enrollments en
  JOIN catalog.term_orders tr ON tr.id = catalog.canonical(en.term_id) AND tr.school_id = en.school_id
  WHERE en.subject = $1 AND en.school_id = $3 AND tr.sort_key BETWEEN $5::integer AND $4::integer
)
SELECT requested.id::text AS id
FROM unnest($2::text[]) requested(id)
WHERE EXISTS(
    SELECT 1 FROM owned en
    WHERE requested.id IN (en.school_id, en.course_id, en.term_id, COALESCE(en.data->>'class_id', ''))
      OR catalog.canonical(requested.id) = catalog.canonical(en.course_id)
      OR COALESCE(en.data->'teacher_ids', '[]'::jsonb) ? requested.id
  )
  OR EXISTS(
    SELECT 1 FROM owned en
    JOIN catalog.projection_heads h ON h.school_id = en.school_id
    JOIN catalog.projection_sports_classes m ON m.version = h.version
      AND m.class_id = catalog.canonical(COALESCE(en.data->>'class_id', ''))
      AND m.source_course_id = catalog.canonical(en.course_id)
      AND m.term_id = catalog.canonical(en.term_id)
      AND m.reason = ''
    WHERE m.project_id = requested.id
  )
ORDER BY requested.id;

-- name: ListReferenceNames :many
SELECT jsonb_build_object('id', requested.id, 'canonical_id', o.id, 'kind', o.kind, 'name', o.name)::jsonb AS data
FROM unnest($1::text[]) requested(id)
JOIN catalog.objects o ON o.id = catalog.canonical(requested.id)
UNION ALL
SELECT jsonb_build_object('id', p.id, 'canonical_id', p.id, 'kind', p.kind, 'name', p.name)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_objects p ON p.version = h.version AND p.id = ANY($1::text[])
WHERE p.data->>'course_type' = 'sports_project'
  AND NOT EXISTS(SELECT 1 FROM catalog.objects o WHERE o.id = p.id);

-- name: ListReviewEnrollments :many
WITH owned AS MATERIALIZED (
  SELECT en.id, en.data, m.project_id, cl.term_key, v.teacher_ids
  FROM catalog.enrollments en
  JOIN catalog.projection_heads h ON h.school_id = en.school_id
  JOIN catalog.projection_sports_classes m ON m.version = h.version
    AND m.class_id = catalog.canonical(COALESCE(en.data->>'class_id', ''))
    AND m.source_course_id = catalog.canonical(en.course_id)
    AND m.term_id = catalog.canonical(en.term_id)
    AND m.reason = ''
  JOIN catalog.projection_objects cl ON cl.version = h.version AND cl.id = m.class_id AND cl.kind = 'class' AND cl.visible
  JOIN catalog.term_orders tr ON tr.id = catalog.canonical(en.term_id) AND tr.school_id = en.school_id
  JOIN catalog.projection_variants v ON v.version = h.version AND v.course_id = m.project_id AND v.class_id = m.class_id
  WHERE en.subject = $1 AND en.school_id = $2 AND en.active
    AND tr.sort_key BETWEEN $8::integer AND $7::integer
    AND m.project_id = $3
    AND ($4::text = '' OR m.term_id = catalog.canonical($4::text))
)
SELECT (owned.data || jsonb_build_object(
  'course_id', owned.project_id,
  'term_order_key', owned.term_key,
  'teacher_ids', (
    SELECT COALESCE(jsonb_agg(DISTINCT catalog.canonical(t.value)), '[]'::jsonb)
    FROM jsonb_array_elements_text(COALESCE(NULLIF(owned.data->'teacher_ids', 'null'::jsonb), '[]'::jsonb)) AS t(value)
    WHERE catalog.canonical(t.value) = ANY(owned.teacher_ids)
  )
))::jsonb AS data
FROM owned
WHERE $5::text = ''
  OR owned.term_key < (SELECT o2.term_key FROM owned o2 WHERE o2.id = $5::text)
  OR (owned.term_key = (SELECT o3.term_key FROM owned o3 WHERE o3.id = $5::text) AND owned.id > $5::text)
ORDER BY owned.term_key DESC, owned.id
LIMIT $6;

-- name: ListOwnReviewCandidatesProjected :many
SELECT jsonb_build_object('course_id', co.id, 'course_name', co.name, 'term_id', tm.id, 'term_name', tm.name)::jsonb AS data
FROM catalog.enrollments en
JOIN catalog.projection_heads h ON h.school_id = en.school_id
LEFT JOIN catalog.projection_aliases ca ON ca.version = h.version AND ca.alias_id = en.course_id
LEFT JOIN catalog.projection_aliases ta ON ta.version = h.version AND ta.alias_id = en.term_id
LEFT JOIN catalog.projection_sports_classes sport ON sport.version = h.version
  AND sport.class_id = catalog.canonical(COALESCE(en.data->>'class_id', ''))
  AND sport.source_course_id = COALESCE(ca.canonical_id, en.course_id)
  AND sport.term_id = COALESCE(ta.canonical_id, en.term_id)
  AND sport.reason = ''
JOIN catalog.projection_objects co ON co.version = h.version AND co.id = COALESCE(sport.project_id, ca.canonical_id, en.course_id) AND co.kind = 'course' AND co.visible
JOIN catalog.projection_objects tm ON tm.version = h.version AND tm.id = COALESCE(ta.canonical_id, en.term_id) AND tm.kind = 'term' AND tm.visible
JOIN catalog.term_orders tr ON tr.id = catalog.canonical(en.term_id) AND tr.school_id = en.school_id
WHERE en.subject = $1 AND en.school_id = $2 AND en.active AND tr.sort_key BETWEEN $4::integer AND $3::integer
  AND EXISTS(SELECT 1 FROM catalog.projection_variants v WHERE v.version = h.version AND v.course_id = co.id AND v.term_id = tm.id)
GROUP BY co.id, co.name, tm.id, tm.name, tm.term_key
ORDER BY tm.term_key DESC, co.id
LIMIT 2001;

-- name: ListOwnReviewCandidatesSource :many
SELECT DISTINCT jsonb_build_object('course_id', co.id, 'course_name', co.name, 'term_id', term.id, 'term_name', term.name)::jsonb AS data
FROM catalog.enrollments en
JOIN catalog.objects co ON co.id = catalog.canonical(en.course_id) AND co.kind = 'course' AND co.school_id = en.school_id
JOIN catalog.objects term ON term.id = catalog.canonical(en.term_id) AND term.kind = 'term' AND term.school_id = en.school_id
JOIN catalog.term_orders tr ON tr.id = term.id AND tr.school_id = en.school_id
WHERE en.subject = $1 AND en.school_id = $2 AND en.active AND tr.sort_key BETWEEN $4::integer AND $3::integer
  AND NOT COALESCE((co.data->'object'->>'inactive')::boolean, false)
  AND NOT COALESCE((term.data->'object'->>'inactive')::boolean, false)
LIMIT 2001;

-- name: HasAnyProjectionHeads :one
SELECT EXISTS(SELECT 1 FROM catalog.projection_heads)::boolean AS exists;

-- name: HasTaughtProjected :one
SELECT EXISTS(
  SELECT 1 FROM catalog.projection_heads h
  CROSS JOIN unnest($1::text[]) requested(id)
  LEFT JOIN catalog.projection_aliases ta ON ta.version = h.version AND ta.alias_id = requested.id
  LEFT JOIN catalog.projection_aliases ca ON ca.version = h.version AND ca.alias_id = $2::text
  JOIN catalog.projection_teaching_history history ON history.version = h.version
    AND history.teacher_id = COALESCE(ta.canonical_id, requested.id)
    AND history.course_id = COALESCE(ca.canonical_id, $2::text)
)::boolean AS exists;

-- name: HasTaughtSource :one
WITH resolved AS (
  SELECT DISTINCT catalog.canonical(input.id) AS id FROM unnest($1::text[]) input(id)
),
teacher_ids AS (
  SELECT id FROM resolved
  UNION
  SELECT r.alias_id FROM catalog.redirects r JOIN resolved ON resolved.id = r.canonical_id
),
course_ids AS (
  SELECT catalog.canonical($2::text) AS id
  UNION
  SELECT alias_id FROM catalog.redirects WHERE canonical_id = catalog.canonical($2::text)
)
SELECT EXISTS(
  SELECT 1 FROM catalog.objects a
  JOIN catalog.objects cl ON cl.id = catalog.canonical(a.class_id) AND cl.kind = 'class' AND cl.school_id = a.school_id
  JOIN catalog.objects tc ON tc.id = catalog.canonical(cl.term_course_id) AND tc.kind = 'term_course' AND tc.school_id = a.school_id
  WHERE a.kind = 'assignment'
    AND a.teacher_id IN (SELECT id FROM teacher_ids)
    AND tc.course_id IN (SELECT id FROM course_ids)
)::boolean AS exists;

-- name: GetTimetable :one
SELECT data FROM catalog.timetables WHERE school_id = $1 AND term_id = $2;

-- name: UpsertTimetable :exec
INSERT INTO catalog.timetables(school_id, term_id, data)
VALUES($1, $2, $3)
ON CONFLICT(school_id, term_id) DO UPDATE SET data = excluded.data;

-- name: GetSchoolTermOrder :one
SELECT sort_key FROM catalog.term_orders WHERE school_id = $1 AND id = catalog.canonical($2::text);

-- name: ListSchoolTermPeriods :many
SELECT (tr.data || jsonb_build_object(
  'week_one_start', COALESCE(tt.data->>'week_one_start', ''),
  'timezone', COALESCE(tt.data->>'timezone', '')
))::jsonb AS data
FROM catalog.term_orders tr
JOIN catalog.objects o ON o.id = tr.id AND o.kind = 'term' AND o.school_id = tr.school_id
LEFT JOIN catalog.timetables tt ON tt.school_id = tr.school_id AND tt.term_id = tr.id
WHERE tr.school_id = $1 AND tr.sort_key >= $3::integer AND tr.id = catalog.canonical(tr.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
ORDER BY tr.sort_key, tr.id
LIMIT $2;

-- name: ListTimetablesBeforeStart :many
SELECT tt.term_id
FROM catalog.timetables tt
JOIN catalog.term_orders tr ON tr.school_id = tt.school_id AND tr.id = catalog.canonical(tt.term_id)
WHERE tt.school_id = $1 AND tr.sort_key > 0 AND tr.sort_key < $2::integer
ORDER BY tt.term_id;

-- name: DeleteTimetablesBeforeStart :execrows
DELETE FROM catalog.timetables tt
USING catalog.term_orders tr
WHERE tt.school_id = $1 AND tr.school_id = tt.school_id
  AND tr.id = catalog.canonical(tt.term_id)
  AND tr.sort_key > 0 AND tr.sort_key < $2::integer;

-- name: UpsertRecentCourse :exec
INSERT INTO catalog.recent_courses(owner, course_id, visited_at)
VALUES($1, $2, $3)
ON CONFLICT(owner, course_id) DO UPDATE SET
  visited_at = GREATEST(catalog.recent_courses.visited_at, excluded.visited_at);

-- name: PruneOwnerRecentCourses :exec
DELETE FROM catalog.recent_courses rc
WHERE rc.owner = $1 AND (
  rc.visited_at <= $2
  OR rc.course_id IN (SELECT rc2.course_id FROM catalog.recent_courses rc2 WHERE rc2.owner = $1 ORDER BY rc2.visited_at DESC, rc2.course_id LIMIT ALL OFFSET 20)
  OR (rc.course_id <> $3 AND catalog.canonical(rc.course_id) = $3)
);

-- name: ListRecentCoursesProjected :many
SELECT jsonb_build_object('course', o.data || catalog.address_field(o.id), 'visited_at', max(r.visited_at), 'resource_count', NULL)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.recent_courses r ON r.owner = $1 AND r.visited_at > $3
LEFT JOIN catalog.projection_aliases a ON a.version = h.version AND a.alias_id = r.course_id
JOIN catalog.projection_objects o ON o.version = h.version AND o.id = COALESCE(a.canonical_id, r.course_id) AND o.kind = 'course' AND o.visible
WHERE h.school_id = $2
GROUP BY o.id, o.data
ORDER BY max(r.visited_at) DESC, o.id
LIMIT 20;

-- name: ListRecentCoursesSource :many
WITH recent AS (
  SELECT catalog.canonical(course_id) AS id, max(visited_at) AS visited_at
  FROM catalog.recent_courses
  WHERE owner = $1 AND visited_at > $3
  GROUP BY catalog.canonical(course_id)
)
SELECT jsonb_build_object('course', catalog.public_object(o.data->'object') || catalog.address_field(o.id), 'visited_at', r.visited_at, 'resource_count', NULL)::jsonb AS data
FROM recent r
JOIN catalog.objects o ON o.id = r.id AND o.kind = 'course' AND o.school_id = $2
WHERE NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
ORDER BY r.visited_at DESC, o.id
LIMIT 20;

-- name: ClearRecentCourses :exec
DELETE FROM catalog.recent_courses WHERE owner = $1;

-- name: PruneRecentCourses :execrows
DELETE FROM catalog.recent_courses
WHERE (owner, course_id) IN (
  SELECT rc.owner, rc.course_id FROM catalog.recent_courses rc
  WHERE rc.visited_at <= $1
  ORDER BY rc.visited_at, rc.owner, rc.course_id
  LIMIT $2
);

-- name: ListSummaryAliasesSource :many
SELECT r.alias_id, r.canonical_id
FROM catalog.redirects r
JOIN catalog.objects o ON o.id = r.canonical_id
WHERE o.school_id = $1 AND o.kind = $2
ORDER BY r.alias_id
LIMIT 100001;

-- name: ListSummaryAliasesProjected :many
SELECT r.alias_id, r.canonical_id
FROM catalog.projection_heads h
JOIN catalog.projection_aliases r ON r.version = h.version
JOIN catalog.projection_objects o ON o.version = h.version AND o.id = r.canonical_id
WHERE h.school_id = $1 AND o.kind = $2
ORDER BY r.alias_id
LIMIT 100001;

-- name: ListAliasesForTargetsSource :many
SELECT canonical_id, alias_id
FROM catalog.redirects
WHERE canonical_id = ANY($1::text[])
ORDER BY 1, 2
LIMIT 100001;

-- name: ListAliasesForTargetsProjected :many
SELECT r.canonical_id, r.alias_id
FROM catalog.projection_heads h
JOIN catalog.projection_aliases r ON r.version = h.version
WHERE r.canonical_id = ANY($1::text[]) AND h.school_id = $2
ORDER BY 1, 2
LIMIT 100001;

-- name: ListAliasesForTargetsMaintenance :many
SELECT canonical_id, alias_id FROM (
  SELECT canonical_id, alias_id FROM catalog.redirects WHERE canonical_id = ANY($1::text[])
  UNION ALL
  SELECT r.canonical_id, r.alias_id
  FROM catalog.projection_heads h
  JOIN catalog.projection_aliases r ON r.version = h.version
  WHERE h.school_id = $2 AND r.canonical_id = ANY($1::text[])
    AND NOT EXISTS (SELECT 1 FROM catalog.objects o WHERE o.id = r.canonical_id)
) merged
ORDER BY 1, 2
LIMIT 100001;
