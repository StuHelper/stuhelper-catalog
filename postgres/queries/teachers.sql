-- name: GrantVerifiedTeacherHomepage :execrows
INSERT INTO catalog.teacher_directory AS td
  (teacher_id, school_id, verified_homepage, verified_homepage_at, updated_at)
VALUES($1, $2, true, $3, $3)
ON CONFLICT(teacher_id) DO UPDATE SET
  verified_homepage = true,
  verified_homepage_at = excluded.verified_homepage_at,
  updated_at = excluded.updated_at
WHERE td.school_id = excluded.school_id AND NOT td.verified_homepage;

-- name: FlushTeachingDirectory :exec
INSERT INTO catalog.teacher_directory(teacher_id, school_id, teaching, teaching_updated_at, updated_at)
SELECT o.id, o.school_id,
  EXISTS(
    SELECT 1 FROM catalog.objects a
    JOIN catalog.objects cl ON cl.id = catalog.canonical(a.class_id) AND cl.kind = 'class' AND cl.school_id = a.school_id
    JOIN catalog.objects tc ON tc.id = catalog.canonical(cl.term_course_id) AND tc.kind = 'term_course' AND tc.school_id = a.school_id
    JOIN catalog.objects co ON co.id = catalog.canonical(tc.course_id) AND co.kind = 'course' AND co.school_id = a.school_id
    WHERE a.kind = 'assignment' AND a.school_id = o.school_id
      AND a.teacher_id IN (SELECT o.id UNION ALL SELECT r.alias_id FROM catalog.redirects r WHERE r.canonical_id = o.id)
  ),
  $2, $2
FROM catalog.objects o
WHERE o.kind = 'teacher' AND o.id IN (SELECT catalog.canonical(id) FROM unnest($1::text[]) ids(id))
ON CONFLICT(teacher_id) DO UPDATE SET
  teaching = excluded.teaching,
  teaching_updated_at = excluded.teaching_updated_at,
  updated_at = excluded.updated_at
WHERE catalog.teacher_directory.teaching IS DISTINCT FROM excluded.teaching;

-- name: ListVerifiedHomepageTeacherIDs :many
SELECT teacher_id FROM catalog.teacher_directory
WHERE school_id = $1 AND verified_homepage AND teacher_id = ANY($2::text[]);

-- name: ListTeacherCandidates :many
SELECT jsonb_build_object(
  'id', o.id,
  'name', o.name,
  'department_id', o.department_id,
  'unit', COALESCE(d.name, ''),
  'title', COALESCE(o.data->'object'->>'biography', ''),
  'teaching', CASE
    WHEN EXISTS(SELECT 1 FROM catalog.projection_heads ph WHERE ph.school_id = $1)
    THEN EXISTS(SELECT 1 FROM catalog.projection_heads h JOIN catalog.projection_objects p ON p.version = h.version AND p.id = o.id AND p.teaching WHERE h.school_id = $1)
    ELSE EXISTS(
      SELECT 1 FROM catalog.objects a
      JOIN catalog.objects cl ON cl.id = catalog.canonical(a.class_id) AND cl.kind = 'class' AND cl.school_id = a.school_id
      JOIN catalog.objects tc ON tc.id = catalog.canonical(cl.term_course_id) AND tc.kind = 'term_course' AND tc.school_id = a.school_id
      JOIN catalog.objects co ON co.id = catalog.canonical(tc.course_id) AND co.kind = 'course' AND co.school_id = a.school_id
      WHERE a.kind = 'assignment' AND a.school_id = o.school_id
        AND a.teacher_id IN (SELECT o.id UNION ALL SELECT r2.alias_id FROM catalog.redirects r2 WHERE r2.canonical_id = o.id)
    )
  END
)::jsonb AS item
FROM catalog.objects o
LEFT JOIN catalog.objects d ON d.id = o.department_id AND d.kind = 'department' AND d.school_id = o.school_id
WHERE o.school_id = $1 AND o.kind = 'teacher' AND o.id > $2
  AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
ORDER BY o.id
LIMIT $3;

-- name: GetUnprojectedDirectoryCounts :one
SELECT
  count(*) FILTER(WHERE td.teaching)::bigint AS teaching,
  count(*) FILTER(WHERE td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id)))::bigint AS official,
  count(*) FILTER(WHERE td.teaching AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id)))::bigint AS both_marks,
  count(*)::bigint AS eligible
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.teacher_id = o.id
WHERE o.school_id = $1 AND o.kind = 'teacher'
  AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND EXISTS(
    SELECT 1 FROM catalog.teacher_directory td2
    WHERE td2.teacher_id = o.id AND td2.school_id = o.school_id
      AND (td2.teaching OR td2.verified_homepage OR (td2.official AND (td2.homepage_manual OR (td2.matched_name = o.name AND td2.matched_department_id = o.department_id))))
  );

-- name: GetTeacherHomepageCounts :one
WITH evidence AS (
  SELECT
    COALESCE(CASE WHEN h.version IS NULL THEN td.teaching ELSE p.teaching END, false) AS teaching,
    COALESCE((td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))), false) AS official,
    COALESCE(td.verified_homepage, false) AS verified_homepage
  FROM catalog.objects o
  LEFT JOIN catalog.teacher_directory td ON td.teacher_id = o.id AND td.school_id = o.school_id
  LEFT JOIN catalog.projection_heads h ON h.school_id = o.school_id
  LEFT JOIN catalog.projection_objects p ON p.version = h.version AND p.id = o.id
  WHERE o.school_id = $1 AND o.kind = 'teacher'
    AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
)
SELECT
  count(*) FILTER(WHERE teaching)::bigint AS teaching,
  count(*) FILTER(WHERE official)::bigint AS official,
  count(*) FILTER(WHERE teaching AND official)::bigint AS both_marks,
  count(*) FILTER(WHERE teaching OR official OR verified_homepage)::bigint AS eligible,
  count(*) FILTER(WHERE verified_homepage)::bigint AS verified_homepage
FROM evidence;

-- name: RefreshTeachingDirectory :execrows
WITH taught AS (
  SELECT DISTINCT catalog.canonical(a.teacher_id) AS id
  FROM catalog.objects a
  JOIN catalog.objects cl ON cl.id = catalog.canonical(a.class_id) AND cl.kind = 'class' AND cl.school_id = a.school_id
  JOIN catalog.objects tc ON tc.id = catalog.canonical(cl.term_course_id) AND tc.kind = 'term_course' AND tc.school_id = a.school_id
  JOIN catalog.objects co ON co.id = catalog.canonical(tc.course_id) AND co.kind = 'course' AND co.school_id = a.school_id
  WHERE a.kind = 'assignment' AND a.school_id = $1
)
INSERT INTO catalog.teacher_directory(teacher_id, school_id, teaching, teaching_updated_at, updated_at)
SELECT o.id, o.school_id, EXISTS(SELECT 1 FROM taught WHERE taught.id = o.id), $2, $2
FROM catalog.objects o
WHERE o.school_id = $1 AND o.kind = 'teacher'
ON CONFLICT(teacher_id) DO UPDATE SET
  teaching = excluded.teaching,
  teaching_updated_at = excluded.teaching_updated_at,
  updated_at = excluded.updated_at
WHERE catalog.teacher_directory.teaching IS DISTINCT FROM excluded.teaching;

-- name: ListTeacherCandidateFingerprintRows :many
SELECT o.id, o.name, o.department_id, COALESCE(d.name, '')::text AS unit
FROM catalog.objects o
LEFT JOIN catalog.objects d ON d.id = o.department_id AND d.kind = 'department' AND d.school_id = o.school_id
WHERE o.school_id = $1 AND o.kind = 'teacher'
  AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
ORDER BY o.id
LIMIT 100001;

-- name: GetTeacherSiteSourceState :one
SELECT revision, digest FROM catalog.teacher_site_sources WHERE school_id = $1;

-- name: HasNewerPartialHomepageSite :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_homepage_sites
  WHERE school_id = $1 AND partial_digest <> '' AND revision >= $2
)::boolean AS exists;

-- name: CountValidTeacherSiteMatches :one
SELECT count(*)::bigint AS count
FROM jsonb_array_elements($1::jsonb) m
JOIN catalog.objects o ON o.id = m->>'teacher_id' AND o.kind = 'teacher' AND o.school_id = $2
  AND o.name = m->>'name' AND o.department_id = m->>'department_id'
WHERE NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id);

-- name: UpsertTeacherSiteSource :exec
INSERT INTO catalog.teacher_site_sources(school_id, source_id, revision, digest, observed_at, updated_at)
VALUES($1, $2, $3, $4, $5, $6)
ON CONFLICT(school_id) DO UPDATE SET
  source_id = excluded.source_id,
  revision = excluded.revision,
  digest = excluded.digest,
  observed_at = excluded.observed_at,
  updated_at = excluded.updated_at;

-- name: HasTeacherHomepageReviewState :one
SELECT EXISTS(SELECT 1 FROM catalog.teacher_homepage_review_state WHERE school_id = $1)::boolean AS exists;

-- name: ClearLegacyTeacherSiteMatches :exec
UPDATE catalog.teacher_directory
SET official = false, official_updated_at = $2, updated_at = $2, matched_name = '', matched_department_id = '', homepage_url = ''
WHERE school_id = $1 AND official;

-- name: UpsertLegacyTeacherSiteMatches :exec
INSERT INTO catalog.teacher_directory(teacher_id, school_id, official, matched_name, matched_department_id, homepage_url, official_updated_at, updated_at)
SELECT m->>'teacher_id', $2, true, m->>'name', m->>'department_id', m->>'url', $3, $3
FROM jsonb_array_elements($1::jsonb) m
ON CONFLICT(teacher_id) DO UPDATE SET
  official = true,
  matched_name = excluded.matched_name,
  matched_department_id = excluded.matched_department_id,
  homepage_url = excluded.homepage_url,
  official_updated_at = excluded.official_updated_at,
  updated_at = excluded.updated_at;

-- name: ClearProjectionPendingHomepageArrays :exec
UPDATE catalog.projection_pending
SET homepage_revoked_ids = '{}', verified_teachers_unavailable_ids = '{}'
WHERE school_id = $1 AND cardinality(homepage_revoked_ids) + cardinality(verified_teachers_unavailable_ids) > 0;

-- name: GetTeacherHomepage :one
SELECT s.profile, p.photo_id, p.media_type, p.width, p.height
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
LEFT JOIN catalog.teacher_homepage_photos p ON p.school_id = s.school_id AND p.site_id = s.site_id AND p.photo_id = s.photo_id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id));

-- name: GetTeacherSitePhotoMeta :one
SELECT p.photo_id, p.media_type, p.width, p.height, p.site_id
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
JOIN catalog.teacher_homepage_photos p ON p.school_id = s.school_id AND p.site_id = s.site_id AND p.photo_id = s.photo_id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
  AND p.photo_id = $3;

-- name: GetTeacherHomepageSourceRevision :one
SELECT s.site_id, s.revision
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id));

-- name: GetTeacherSiteDecisionState :one
SELECT
  COALESCE(s.name, d.name, '')::text AS name,
  COALESCE(s.unit, d.unit, '')::text AS unit,
  COALESCE(s.reason <> 'site_unavailable', false)::boolean AS present,
  (s.site_id IS NOT NULL)::boolean AS listed,
  COALESCE(d.revision, 0)::bigint AS decision_revision,
  COALESCE(d.action, '')::text AS old_action,
  COALESCE(d.teacher_id, '')::text AS old_teacher
FROM (SELECT $1::text AS school_id, $2::text AS site_id) k
LEFT JOIN catalog.teacher_homepage_sites s ON s.school_id = k.school_id AND s.site_id = k.site_id
LEFT JOIN catalog.teacher_homepage_decisions d ON d.school_id = k.school_id AND d.site_id = k.site_id
WHERE s.site_id IS NOT NULL OR d.site_id IS NOT NULL;

-- name: UpsertTeacherSiteDecision :exec
INSERT INTO catalog.teacher_homepage_decisions(school_id, site_id, revision, action, teacher_id, name, unit, updated_at)
VALUES($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT(school_id, site_id) DO UPDATE SET
  revision = excluded.revision,
  action = excluded.action,
  teacher_id = excluded.teacher_id,
  name = excluded.name,
  unit = excluded.unit,
  updated_at = excluded.updated_at;

-- name: MarkHomepageProjectionPending :execrows
WITH current AS (
  SELECT changed.id,
    COALESCE(o.id = catalog.canonical(o.id) AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false), false) AS active,
    COALESCE((td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id)))), false) AS homepage,
    COALESCE(td.verified_homepage, false) AS independently_approved
  FROM unnest($2::text[]) changed(id)
  LEFT JOIN catalog.objects o ON o.id = changed.id AND o.school_id = $1
  LEFT JOIN catalog.teacher_directory td ON td.teacher_id = o.id AND td.school_id = $1
)
INSERT INTO catalog.projection_pending AS pending(school_id, requested_at, updated_at, homepage_revoked_ids, verified_teachers_unavailable_ids)
SELECT $1, clock_timestamp(), clock_timestamp(),
  ARRAY(SELECT c1.id FROM current c1 WHERE NOT (c1.active AND c1.homepage)),
  ARRAY(SELECT c2.id FROM current c2 WHERE c2.independently_approved AND NOT c2.active)
WHERE EXISTS(SELECT 1 FROM catalog.projection_heads ph WHERE ph.school_id = $1)
ON CONFLICT(school_id) DO UPDATE SET
  updated_at = GREATEST(excluded.updated_at, pending.updated_at + interval '1 microsecond'),
  homepage_revoked_ids = ARRAY(
    SELECT kept1.id FROM unnest(pending.homepage_revoked_ids) kept1(id) WHERE kept1.id <> ALL($2::text[])
    UNION ALL SELECT unnest(excluded.homepage_revoked_ids)
  ),
  verified_teachers_unavailable_ids = ARRAY(
    SELECT kept2.id FROM unnest(pending.verified_teachers_unavailable_ids) kept2(id) WHERE kept2.id <> ALL($2::text[])
    UNION ALL SELECT unnest(excluded.verified_teachers_unavailable_ids)
  );

-- name: IsActiveHomepageTeacher :one
SELECT EXISTS(
  SELECT 1 FROM catalog.objects o
  WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
    AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
)::boolean AS active;

-- name: GetTeacherHomepageBodyMedia :one
SELECT s.body_media
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id));

-- name: GetTeacherHomepageBodyImageMeta :one
SELECT i.image_id, i.media_type, i.width, i.height, i.size_bytes
FROM catalog.objects o
JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
JOIN catalog.teacher_homepage_sites s ON s.school_id = td.school_id AND s.site_id = td.homepage_site_id
JOIN catalog.teacher_homepage_body_refs r ON r.school_id = s.school_id AND r.site_id = s.site_id AND r.source_url = s.url
JOIN catalog.teacher_homepage_body_images i ON i.image_id = r.image_id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND s.reason <> 'site_unavailable'
  AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
  AND i.image_id = $3;

-- name: DeleteStaleTeacherBodyRefs :exec
DELETE FROM catalog.teacher_homepage_body_refs r
USING catalog.teacher_homepage_sites s
WHERE r.school_id = $1 AND s.school_id = r.school_id AND s.site_id = r.site_id
  AND (r.source_url <> s.url OR NOT EXISTS (
    SELECT 1 FROM jsonb_array_elements(s.body_media) b(item)
    JOIN catalog.teacher_homepage_body_images i ON item->>'kind' = 'image'
      AND i.image_id = item->'image'->>'id'
      AND i.media_type = item->'image'->>'content_type'
      AND i.width::text = item->'image'->>'width'
      AND i.height::text = item->'image'->>'height'
      AND i.size_bytes::text = item->'image'->>'size_bytes'
    WHERE i.image_id = r.image_id
  ));

-- name: StripMissingTeacherBodyImages :exec
UPDATE catalog.teacher_homepage_sites s
SET body_media = (
  SELECT jsonb_agg(
    CASE WHEN item ? 'image' AND NOT EXISTS (
      SELECT 1 FROM catalog.teacher_homepage_body_refs r
      JOIN catalog.teacher_homepage_body_images i ON i.image_id = r.image_id
        AND item->>'kind' = 'image'
        AND i.image_id = item->'image'->>'id'
        AND i.media_type = item->'image'->>'content_type'
        AND i.width::text = item->'image'->>'width'
        AND i.height::text = item->'image'->>'height'
        AND i.size_bytes::text = item->'image'->>'size_bytes'
      WHERE r.school_id = s.school_id AND r.site_id = s.site_id AND r.source_url = s.url
    ) THEN item - 'image' ELSE item END
    ORDER BY ordinality
  )
  FROM jsonb_array_elements(s.body_media) WITH ORDINALITY b(item, ordinality)
)
WHERE s.school_id = $1 AND EXISTS (
  SELECT 1 FROM jsonb_array_elements(s.body_media) b(item)
  WHERE item ? 'image' AND NOT EXISTS (
    SELECT 1 FROM catalog.teacher_homepage_body_refs r
    JOIN catalog.teacher_homepage_body_images i ON i.image_id = r.image_id
      AND item->>'kind' = 'image'
      AND i.image_id = item->'image'->>'id'
      AND i.media_type = item->'image'->>'content_type'
      AND i.width::text = item->'image'->>'width'
      AND i.height::text = item->'image'->>'height'
      AND i.size_bytes::text = item->'image'->>'size_bytes'
    WHERE r.school_id = s.school_id AND r.site_id = s.site_id AND r.source_url = s.url
  )
);

-- name: ListRetainedBodyImageRefs :many
SELECT site_id, image_id FROM catalog.teacher_homepage_body_refs WHERE school_id = $1;

-- name: HasStoredBodyImage :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_homepage_body_images
  WHERE image_id = $1 AND media_type = $2 AND width = $3 AND height = $4 AND size_bytes = $5
)::boolean AS stored;

-- name: DeleteOrphanBodyImages :exec
DELETE FROM catalog.teacher_homepage_body_images i
WHERE NOT EXISTS (SELECT 1 FROM catalog.teacher_homepage_body_refs r WHERE r.image_id = i.image_id);

-- name: SumBodyImageBytes :one
SELECT COALESCE(sum(size_bytes), 0)::bigint AS used FROM catalog.teacher_homepage_body_images;

-- name: InsertBodyImage :exec
INSERT INTO catalog.teacher_homepage_body_images(image_id, media_type, width, height, size_bytes, data)
VALUES($1, $2, $3, $4, $5, $6);

-- name: InsertBodyImageRef :exec
INSERT INTO catalog.teacher_homepage_body_refs(school_id, site_id, image_id, source_url)
VALUES($1, $2, $3, $4);

-- name: GetTeacherHomepageControls :one
SELECT
  COALESCE(saved.revision, 0)::bigint AS revision,
  COALESCE(saved.page_visibility, 'visible')::text AS page_visibility,
  COALESCE(td.verified_homepage, false)::boolean AS independent,
  COALESCE(saved.rules, '[]'::jsonb)::jsonb AS rules
FROM catalog.objects o
LEFT JOIN catalog.teacher_homepage_controls saved ON saved.school_id = o.school_id AND saved.teacher_id = o.id
LEFT JOIN catalog.teacher_directory td ON td.school_id = o.school_id AND td.teacher_id = o.id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: SaveTeacherHomepageControls :execrows
INSERT INTO catalog.teacher_homepage_controls AS publication
  (school_id, teacher_id, revision, page_visibility, rules, updated_at)
SELECT o.school_id, o.id, $3, $4, $5::jsonb, $6
FROM catalog.objects o
LEFT JOIN catalog.teacher_homepage_controls saved ON saved.school_id = o.school_id AND saved.teacher_id = o.id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND COALESCE(saved.revision, 0) = $3::bigint - 1
ON CONFLICT(school_id, teacher_id) DO UPDATE SET
  revision = excluded.revision,
  page_visibility = excluded.page_visibility,
  rules = excluded.rules,
  updated_at = excluded.updated_at
WHERE publication.revision = excluded.revision - 1;

-- name: GetTeacherHomepageAllowlist :one
SELECT
  COALESCE(saved.revision, 0)::bigint AS revision,
  COALESCE(saved.fields, '[]'::jsonb)::jsonb AS fields
FROM catalog.objects o
LEFT JOIN catalog.teacher_homepage_allowlists saved ON saved.school_id = o.id
WHERE o.id = $1 AND o.kind = 'school' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: SaveTeacherHomepageAllowlist :execrows
INSERT INTO catalog.teacher_homepage_allowlists AS allowlist(school_id, revision, fields, updated_at)
SELECT o.id, $2, $3::jsonb, $4
FROM catalog.objects o
LEFT JOIN catalog.teacher_homepage_allowlists saved ON saved.school_id = o.id
WHERE o.id = $1 AND o.kind = 'school' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND COALESCE(saved.revision, 0) = $2::bigint - 1
ON CONFLICT(school_id) DO UPDATE SET
  revision = excluded.revision,
  fields = excluded.fields,
  updated_at = excluded.updated_at
WHERE allowlist.revision = excluded.revision - 1;

-- name: GetTeacherHomepageOverridePhotoMeta :one
SELECT p.photo_id, p.media_type, p.width, p.height
FROM catalog.objects o
JOIN catalog.teacher_homepage_override_photos p ON p.school_id = o.school_id AND p.teacher_id = o.id
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND p.photo_id = $3;

-- name: SaveTeacherHomepageOverridePhoto :execrows
INSERT INTO catalog.teacher_homepage_override_photos(school_id, teacher_id, photo_id, media_type, width, height, data)
SELECT o.school_id, o.id, $3, $4, $5, $6, $7
FROM catalog.objects o
WHERE o.school_id = $1 AND o.id = $2 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
ON CONFLICT(school_id, teacher_id) DO UPDATE SET
  photo_id = excluded.photo_id,
  media_type = excluded.media_type,
  width = excluded.width,
  height = excluded.height,
  data = excluded.data;

-- name: DeleteTeacherHomepageOverridePhoto :exec
DELETE FROM catalog.teacher_homepage_override_photos WHERE school_id = $1 AND teacher_id = $2;

-- name: DeleteStaleTeacherHomepageSites :exec
DELETE FROM catalog.teacher_homepage_sites WHERE school_id = $1 AND revision <> $2;

-- name: UpsertHomepageSites :exec
INSERT INTO catalog.teacher_homepage_sites(
  school_id, site_id, revision, name, unit, url, reason, candidate_ids, candidate_count,
  profile, body_media, photo_id, auto_teacher_id, auto_name, auto_department_id
)
SELECT $1, r->>'site_id', $2, r->>'name', r->>'unit', r->>'url', r->>'reason',
  COALESCE(ARRAY(SELECT jsonb_array_elements_text(COALESCE(NULLIF(r->'candidate_ids', 'null'::jsonb), '[]'::jsonb))), ARRAY[]::text[]),
  (r->>'candidate_count')::bigint,
  r->'profile',
  r->'body_media',
  COALESCE(r->>'photo_id', ''),
  COALESCE(r->>'auto_teacher_id', ''),
  COALESCE(r->>'auto_name', ''),
  COALESCE(r->>'auto_department_id', '')
FROM jsonb_array_elements($3::jsonb) r
ON CONFLICT(school_id, site_id) DO UPDATE SET
  revision = excluded.revision,
  name = excluded.name,
  unit = excluded.unit,
  partial_dates = '{}',
  partial_base = NULL,
  partial_digest = '',
  url = excluded.url,
  reason = excluded.reason,
  candidate_ids = excluded.candidate_ids,
  candidate_count = excluded.candidate_count,
  profile = excluded.profile,
  body_media = excluded.body_media,
  photo_id = excluded.photo_id,
  auto_teacher_id = excluded.auto_teacher_id,
  auto_name = excluded.auto_name,
  auto_department_id = excluded.auto_department_id;

-- name: DeleteTeacherHomepageTeachers :exec
DELETE FROM catalog.teacher_homepage_teachers WHERE school_id = $1;

-- name: InsertTeacherHomepageTeachers :execrows
INSERT INTO catalog.teacher_homepage_teachers(school_id, teacher_id, reason, candidate_ids, candidate_count)
SELECT $1, o.id, r->>'reason',
  COALESCE(ARRAY(SELECT jsonb_array_elements_text(COALESCE(NULLIF(r->'candidate_ids', 'null'::jsonb), '[]'::jsonb))), ARRAY[]::text[]),
  (r->>'candidate_count')::bigint
FROM jsonb_array_elements($2::jsonb) r
JOIN catalog.objects o ON o.id = r->>'teacher_id' AND o.school_id = $1 AND o.kind = 'teacher'
WHERE o.id = catalog.canonical(o.id);

-- name: ListReusableHomepagePhotos :many
SELECT p.site_id, p.photo_id, p.media_type, p.width, p.height
FROM catalog.teacher_homepage_photos p
JOIN catalog.teacher_homepage_sites s ON s.school_id = p.school_id AND s.site_id = p.site_id AND s.photo_id = p.photo_id
WHERE p.school_id = $1;

-- name: DeleteStaleHomepagePhotos :exec
DELETE FROM catalog.teacher_homepage_photos p
USING catalog.teacher_homepage_sites s
WHERE p.school_id = $1 AND s.school_id = p.school_id AND s.site_id = p.site_id AND s.photo_id <> p.photo_id;

-- name: BumpHomepageReviewState :exec
INSERT INTO catalog.teacher_homepage_review_state(school_id, revision)
VALUES($1, 1)
ON CONFLICT(school_id) DO UPDATE SET revision = teacher_homepage_review_state.revision + 1;

-- name: ApplyHomepageMembership :many
WITH links AS MATERIALIZED (
  SELECT d.teacher_id, s.site_id, s.url, ''::text AS name, ''::text AS department_id, true AS manual
  FROM catalog.teacher_homepage_decisions d
  JOIN catalog.teacher_homepage_sites s ON s.school_id = d.school_id AND s.site_id = d.site_id
  WHERE d.school_id = $1 AND d.action = 'bind' AND s.reason <> 'site_unavailable'
  UNION ALL
  SELECT s.auto_teacher_id, s.site_id, s.url, s.auto_name, s.auto_department_id, false
  FROM catalog.teacher_homepage_sites s
  WHERE s.school_id = $1 AND s.reason <> 'site_unavailable' AND s.auto_teacher_id <> ''
    AND NOT EXISTS(
      SELECT 1 FROM catalog.teacher_homepage_decisions d
      WHERE d.school_id = $1 AND (
        (d.site_id = s.site_id AND d.action IN ('bind', 'reject'))
        OR (d.teacher_id = s.auto_teacher_id AND d.action = 'bind')
      )
    )
), cleared AS (
  UPDATE catalog.teacher_directory td
  SET official = false, matched_name = '', matched_department_id = '', homepage_url = '',
    homepage_site_id = '', homepage_manual = false, official_updated_at = $2, updated_at = $2
  WHERE td.school_id = $1 AND td.official AND NOT EXISTS(SELECT 1 FROM links l WHERE l.teacher_id = td.teacher_id)
    AND NOT (td.homepage_site_id = '' AND EXISTS (
      SELECT 1 FROM catalog.teacher_site_sources src
      CROSS JOIN LATERAL jsonb_array_elements(COALESCE(src.legacy_text_receipt->'held', '[]'::jsonb)) h
      JOIN catalog.teacher_homepage_sites hs ON hs.school_id = $1 AND hs.site_id = h->>'site_id'
      WHERE src.school_id = $1 AND hs.revision = (src.legacy_text_receipt->>'source_revision')::bigint
        AND hs.url = td.homepage_url AND h->>'teacher_id' = td.teacher_id
        AND NOT EXISTS (
          SELECT 1 FROM catalog.teacher_homepage_decisions d2
          WHERE d2.school_id = $1 AND d2.site_id = h->>'site_id' AND d2.action IN ('bind', 'reject')
        )
    ))
  RETURNING td.teacher_id
), activated AS (
  INSERT INTO catalog.teacher_directory AS td(teacher_id, school_id, official, matched_name, matched_department_id, homepage_url, homepage_site_id, homepage_manual, official_updated_at, updated_at)
  SELECT l.teacher_id, $1, true, l.name, l.department_id, l.url, l.site_id, l.manual, $2, $2 FROM links l
  ON CONFLICT(teacher_id) DO UPDATE SET
    official = true,
    matched_name = excluded.matched_name,
    matched_department_id = excluded.matched_department_id,
    homepage_url = excluded.homepage_url,
    homepage_site_id = excluded.homepage_site_id,
    homepage_manual = excluded.homepage_manual,
    official_updated_at = excluded.official_updated_at,
    updated_at = excluded.updated_at
  WHERE NOT td.official
    OR (td.matched_name, td.matched_department_id, td.homepage_url, td.homepage_site_id, td.homepage_manual)
       IS DISTINCT FROM (excluded.matched_name, excluded.matched_department_id, excluded.homepage_url, excluded.homepage_site_id, excluded.homepage_manual)
  RETURNING td.teacher_id
)
SELECT teacher_id FROM cleared UNION ALL SELECT teacher_id FROM activated;

-- name: UpsertHomepagePhoto :exec
INSERT INTO catalog.teacher_homepage_photos(school_id, site_id, photo_id, media_type, width, height, data)
VALUES($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT(school_id, site_id, photo_id) DO UPDATE SET
  media_type = excluded.media_type,
  width = excluded.width,
  height = excluded.height,
  data = excluded.data;

-- name: GetHomepageDetailScopeRevisions :one
SELECT s.revision AS source_revision, r.revision AS review_revision
FROM catalog.teacher_site_sources s
JOIN catalog.teacher_homepage_review_state r ON r.school_id = s.school_id
WHERE s.school_id = $1;

-- name: ListHomepageDetailScopeSites :many
WITH matches AS (
  SELECT td.homepage_site_id AS site_id, td.teacher_id
  FROM catalog.teacher_directory td
  JOIN catalog.objects o ON o.id = td.teacher_id AND o.school_id = td.school_id
  WHERE td.school_id = $1 AND td.homepage_site_id <> ''
    AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
    AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
)
SELECT jsonb_build_object('site_id', s.site_id, 'url', s.url, 'name', s.name, 'teacher_id', COALESCE(m.teacher_id, ''))::jsonb AS item
FROM catalog.teacher_homepage_sites s
LEFT JOIN matches m ON m.site_id = s.site_id
WHERE s.school_id = $1
ORDER BY s.site_id
LIMIT 20001;

-- name: LockHomepageSiteForPartialPatch :one
SELECT
  s.revision,
  s.profile,
  s.partial_base,
  s.partial_digest,
  (rev.revision = $5 AND EXISTS(
    SELECT 1 FROM catalog.teacher_directory td
    JOIN catalog.objects o ON o.id = td.teacher_id AND o.school_id = td.school_id
    WHERE td.school_id = $1 AND td.homepage_site_id = s.site_id AND td.teacher_id = $6
      AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
      AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
      AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
  ))::boolean AS matched
FROM catalog.teacher_homepage_sites s
JOIN catalog.teacher_site_sources src ON src.school_id = s.school_id
JOIN catalog.teacher_homepage_review_state rev ON rev.school_id = s.school_id
WHERE s.school_id = $1 AND s.site_id = $2 AND s.url = $3 AND src.revision = $4
FOR UPDATE OF s;

-- name: UpdateHomepageSitePartialProfile :exec
UPDATE catalog.teacher_homepage_sites
SET profile = $3::jsonb, partial_base = $4::jsonb, partial_digest = $5, revision = $6, partial_dates = partial_dates || $7::jsonb
WHERE school_id = $1 AND site_id = $2;

-- name: UpdateHomepageSitePhotoID :exec
UPDATE catalog.teacher_homepage_sites SET photo_id = $3 WHERE school_id = $1 AND site_id = $2;

-- name: DeleteOtherHomepageSitePhotos :exec
DELETE FROM catalog.teacher_homepage_photos WHERE school_id = $1 AND site_id = $2 AND photo_id <> $3;

-- name: WithdrawHomepageSitePartial :exec
UPDATE catalog.teacher_homepage_sites
SET reason = 'site_unavailable', profile = '{}', photo_id = '', body_media = '[]',
  partial_base = NULL, partial_digest = $3, partial_dates = '{}', revision = $4
WHERE school_id = $1 AND site_id = $2;

-- name: DeleteAllHomepageSitePhotos :exec
DELETE FROM catalog.teacher_homepage_photos WHERE school_id = $1 AND site_id = $2;

-- name: DeleteAllHomepageSiteBodyRefs :exec
DELETE FROM catalog.teacher_homepage_body_refs WHERE school_id = $1 AND site_id = $2;

-- name: InsertTeacherHomepageRequest :execrows
INSERT INTO catalog.teacher_homepage_requests(id, school_id, teacher_id, submitter, status, revision, created_at, data)
SELECT $1, o.school_id, o.id, $4, 'pending', 1, $5, $6
FROM catalog.objects o
WHERE o.school_id = $2 AND o.id = $3 AND o.id = catalog.canonical(o.id) AND o.kind = 'teacher'
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: GetTeacherHomepageRequestBySchool :one
SELECT jsonb_build_object(
  'request', r.data || jsonb_build_object('id', r.id, 'teacher_id', r.teacher_id, 'status', r.status, 'revision', r.revision, 'created_at', r.created_at, 'resolved_at', r.resolved_at),
  'school_id', r.school_id,
  'submitter', r.submitter
)::jsonb AS item
FROM catalog.teacher_homepage_requests r
WHERE r.school_id = $1 AND r.id = $2 AND (r.retention_due_at IS NULL OR r.retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'));

-- name: GetTeacherHomepageRequestByOwner :one
SELECT jsonb_build_object(
  'request', r.data || jsonb_build_object('id', r.id, 'teacher_id', r.teacher_id, 'status', r.status, 'revision', r.revision, 'created_at', r.created_at, 'resolved_at', r.resolved_at),
  'school_id', r.school_id,
  'submitter', r.submitter
)::jsonb AS item
FROM catalog.teacher_homepage_requests r
WHERE r.submitter = $1 AND r.id = $2 AND (r.retention_due_at IS NULL OR r.retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'));

-- name: FindTeacherHomepageRequestRef :one
SELECT id, school_id, teacher_id, submitter, status, revision
FROM catalog.teacher_homepage_requests
WHERE id = $1 AND (retention_due_at IS NULL OR retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'));

-- name: ListTeacherHomepageRequestRefsForOwner :many
SELECT id, school_id, teacher_id, submitter, status, revision
FROM catalog.teacher_homepage_requests
WHERE submitter = $1 AND id = ANY($2::text[]) AND (retention_due_at IS NULL OR retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'))
ORDER BY id;

-- name: CountTeacherHomepageRequestsSince :one
SELECT count(*)::bigint AS count
FROM (
  SELECT 1 FROM catalog.teacher_homepage_requests
  WHERE submitter = $1 AND created_at > $2
  LIMIT $3
) recent;

-- name: InsertTeacherHomepageRequestPhoto :execrows
INSERT INTO catalog.teacher_homepage_request_photos(request_id, photo_id, media_type, width, height, data)
SELECT r.id, $3, $4, $5, $6, $7
FROM catalog.teacher_homepage_requests r
WHERE r.school_id = $1 AND r.id = $2 AND r.status = 'pending';

-- name: GetTeacherHomepageRequestPhotoMeta :one
SELECT p.photo_id, p.media_type, p.width, p.height
FROM catalog.teacher_homepage_request_photos p
JOIN catalog.teacher_homepage_requests r ON r.id = p.request_id
WHERE r.school_id = $1 AND r.id = $2 AND (r.retention_due_at IS NULL OR r.retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'));

-- name: LinkTeacherHomepageRequestReplay :exec
INSERT INTO catalog.teacher_homepage_request_replays(request_id, key) VALUES($1, $2);

-- name: ListTeacherHomepageRequestsPage :one
WITH filtered AS NOT MATERIALIZED (
  SELECT req.id, req.created_at, req.data_bytes
  FROM catalog.teacher_homepage_requests req
  WHERE req.school_id = $1 AND ($2::text = '' OR req.teacher_id = $2::text) AND ($3::text = '' OR req.submitter = $3::text) AND ($4::text = '' OR req.status = $4::text)
    AND (req.retention_due_at IS NULL OR req.retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'))
), candidates AS (
  SELECT f.id, f.created_at, f.data_bytes FROM filtered f
  WHERE ($5::timestamptz IS NULL OR (f.created_at, f.id) < ($5, $6::text COLLATE "C"))
  ORDER BY f.created_at DESC, f.id DESC
  LIMIT ($7::integer + 1)
), ranked AS (
  SELECT c.id,
    row_number() OVER ordered AS pos,
    sum(c.data_bytes + 1024) OVER ordered AS running_bytes
  FROM candidates c
  WINDOW ordered AS (ORDER BY c.created_at DESC, c.id DESC ROWS UNBOUNDED PRECEDING)
), page AS (
  SELECT rk.id FROM ranked rk WHERE rk.pos <= $7::integer AND (rk.running_bytes <= $8::bigint OR rk.pos = 1)
)
SELECT jsonb_build_object(
  'total', (SELECT count(*) FROM filtered),
  'more', (SELECT count(*) FROM candidates) > (SELECT count(*) FROM page),
  'items', COALESCE((
    SELECT jsonb_agg(
      jsonb_build_object(
        'request', r.data || jsonb_build_object('id', r.id, 'teacher_id', r.teacher_id, 'status', r.status, 'revision', r.revision, 'created_at', r.created_at, 'resolved_at', r.resolved_at),
        'school_id', r.school_id,
        'submitter', r.submitter
      ) ORDER BY r.created_at DESC, r.id DESC
    )
    FROM page p JOIN catalog.teacher_homepage_requests r ON r.id = p.id
  ), '[]'::jsonb)
)::jsonb AS page;

-- name: ResolveTeacherHomepageRequest :execrows
UPDATE catalog.teacher_homepage_requests
SET status = $4, revision = $5, resolved_at = $6,
  data = data || jsonb_strip_nulls(jsonb_build_object('resolution_note', NULLIF($7::text, '')))
WHERE school_id = $1 AND id = $2 AND teacher_id = $3 AND status = 'pending' AND revision = $5 - 1;

-- name: CleanupTeacherHomepageRequests :one
SELECT catalog.cleanup_teacher_homepage_requests()::bigint AS removed;

-- name: LockTeacherSiteSourceForRestore :one
SELECT
  (legacy_text_receipt IS NOT NULL)::boolean AS restored,
  COALESCE(
    legacy_text_receipt->>'file_sha256' = $5::text
    AND legacy_text_receipt->>'input_sha256' = $6::text
    AND legacy_text_receipt->'checked_at' = $7::jsonb
    AND COALESCE(legacy_text_receipt->'held', '[]'::jsonb) = $8::jsonb,
    false
  )::boolean AS identical
FROM catalog.teacher_site_sources
WHERE school_id = $1 AND source_id = $2 AND revision = $3 AND observed_at = $4
FOR UPDATE;

-- name: CheckLegacyRestorePreconditions :one
SELECT (
  NOT EXISTS(SELECT 1 FROM catalog.teacher_homepage_sites s WHERE s.school_id = $1)
  AND NOT EXISTS(SELECT 1 FROM catalog.teacher_homepage_teachers t WHERE t.school_id = $1)
  AND EXISTS(SELECT 1 FROM catalog.teacher_unmatched_snapshots u WHERE u.school_id = $1 AND u.revision = $2 AND u.observed_at = $3)
)::boolean AS ready;

-- name: SaveLegacyTextRestoreReceipt :exec
UPDATE catalog.teacher_site_sources
SET legacy_text_receipt = jsonb_build_object(
  'file_sha256', $2::text,
  'input_sha256', $3::text,
  'source_revision', revision,
  'observed_at', observed_at,
  'restored_at', $4::timestamptz,
  'execution_revision', $5::bigint,
  'checked_at', $6::jsonb,
  'held', $7::jsonb
)
WHERE school_id = $1;

-- name: VerifyLegacyHomepageMembership :one
WITH held AS (
  SELECT
    h->>'site_id' AS site_id,
    h->>'teacher_id' AS teacher_id,
    h->>'department_id' AS department_id,
    h->>'reason' AS reason
  FROM jsonb_array_elements($3::jsonb) h
), verified_hold AS (
  SELECT h.site_id, h.teacher_id
  FROM held h
  JOIN catalog.teacher_homepage_sites s ON s.school_id = $1 AND s.site_id = h.site_id AND s.reason = h.reason AND s.auto_teacher_id = ''
  JOIN catalog.teacher_directory td ON td.school_id = $1 AND td.teacher_id = h.teacher_id AND td.homepage_url = s.url
  JOIN catalog.objects o ON o.id = td.teacher_id AND o.school_id = $1 AND o.kind = 'teacher' AND o.id = catalog.canonical(o.id)
  WHERE td.official AND NOT td.homepage_manual AND td.homepage_site_id = '' AND td.matched_name = o.name
    AND td.matched_department_id = h.department_id AND o.department_id = h.department_id
    AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS(
      SELECT 1 FROM catalog.teacher_homepage_decisions d
      WHERE d.school_id = $1 AND (
        (d.site_id = h.site_id AND d.action IN ('reject', 'bind'))
        OR (d.teacher_id = h.teacher_id AND d.action = 'bind')
      )
    )
), expected AS (
  SELECT m->>'teacher_id' AS teacher_id, m->>'name' AS name, m->>'department_id' AS department_id, m->>'url' AS url
  FROM jsonb_array_elements($2::jsonb) m
), actual AS (
  SELECT td.teacher_id, td.matched_name AS name, td.matched_department_id AS department_id, td.homepage_url AS url
  FROM catalog.teacher_directory td
  WHERE td.school_id = $1 AND td.official AND NOT td.homepage_manual
    AND td.teacher_id NOT IN (SELECT vh.teacher_id FROM verified_hold vh)
), pending AS (
  SELECT s.site_id, s.name, s.unit, s.reason, s.candidate_count
  FROM catalog.teacher_homepage_sites s
  WHERE s.school_id = $1 AND s.reason <> '' AND s.site_id NOT IN (SELECT vh.site_id FROM verified_hold vh)
), legacy AS (
  SELECT u.site_id, u.data->>'name' AS name, u.data->>'unit' AS unit, u.reason, (u.data->>'candidate_count')::bigint AS candidate_count
  FROM catalog.teacher_unmatched_sites u
  WHERE u.school_id = $1
)
SELECT (
  (SELECT count(*) FROM verified_hold) = (SELECT count(*) FROM held)
  AND NOT EXISTS ((SELECT * FROM actual EXCEPT SELECT * FROM expected) UNION ALL (SELECT * FROM expected EXCEPT SELECT * FROM actual))
  AND NOT EXISTS ((SELECT * FROM legacy EXCEPT SELECT * FROM pending) UNION ALL (SELECT * FROM pending EXCEPT SELECT * FROM legacy))
)::boolean AS same;

-- name: ReadTeacherSiteReviewsPage :one
WITH state AS (SELECT rs.revision FROM catalog.teacher_homepage_review_state rs WHERE rs.school_id = $1),
matches AS (
  SELECT td.homepage_site_id AS site_id, td.teacher_id
  FROM catalog.teacher_directory td
  JOIN catalog.objects o ON o.id = td.teacher_id AND o.school_id = td.school_id
  WHERE td.school_id = $1 AND td.homepage_site_id <> ''
    AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
    AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
), site_rows AS (
  SELECT
    COALESCE(s.site_id, d.site_id) AS site_id,
    COALESCE(s.name, d.name) AS name,
    COALESCE(s.unit, d.unit) AS unit,
    COALESCE(s.reason, 'site_unavailable') AS reason,
    COALESCE(s.reason <> 'site_unavailable', false) AS present,
    COALESCE(s.candidate_ids, '{}'::text[]) AS candidate_ids,
    COALESCE(s.candidate_count, 0) AS candidate_count,
    s.auto_teacher_id,
    COALESCE(d.revision, 0) AS decision_revision,
    CASE WHEN d.action IN ('bind', 'reject') THEN d.action ELSE '' END AS action,
    d.teacher_id AS decision_teacher_id
  FROM (SELECT * FROM catalog.teacher_homepage_sites s1 WHERE s1.school_id = $1) s
  FULL JOIN (SELECT * FROM catalog.teacher_homepage_decisions d1 WHERE d1.school_id = $1) d ON d.site_id = s.site_id
  WHERE EXISTS(SELECT 1 FROM state) AND (s.site_id IS NOT NULL OR d.action IN ('bind', 'reject'))
), filtered AS (
  SELECT sr.*, m.teacher_id AS matched_teacher_id
  FROM site_rows sr
  LEFT JOIN matches m ON m.site_id = sr.site_id
  WHERE ($2::text = 'all' OR ($2::text = 'decided' AND sr.action <> '') OR ($2::text = 'pending' AND sr.action = '' AND m.teacher_id IS NULL))
    AND ($3::text = '' OR strpos(sr.site_id, lower($3::text)) > 0 OR strpos(lower(sr.name), lower($3::text)) > 0 OR strpos(lower(sr.unit), lower($3::text)) > 0)
), page AS (
  SELECT * FROM filtered f WHERE f.site_id > $4::text ORDER BY f.site_id LIMIT $5::integer
), items AS (
  SELECT p.site_id, jsonb_build_object(
    'site_id', p.site_id, 'name', p.name, 'unit', p.unit, 'present', p.present,
    'reason', CASE
      WHEN NOT p.present THEN 'site_unavailable'
      WHEN p.action = 'bind' AND p.matched_teacher_id IS NULL THEN 'snapshot_changed'
      WHEN p.matched_teacher_id IS NOT NULL OR p.action <> '' THEN ''
      WHEN p.reason <> '' THEN p.reason
      WHEN reserved.site_id IS NOT NULL THEN 'manual_conflict'
      ELSE 'snapshot_changed' END,
    'matched_teacher_id', COALESCE(p.matched_teacher_id, ''),
    'decision', CASE WHEN p.action <> '' THEN jsonb_build_object('action', p.action, 'teacher_id', p.decision_teacher_id) END,
    'decision_revision', p.decision_revision, 'candidate_count', p.candidate_count,
    'candidates', candidates.items, 'biography_excerpt', left(s.profile->>'biography', 320),
    'discipline', s.profile->>'discipline'
  ) AS item
  FROM page p
  LEFT JOIN catalog.teacher_homepage_sites s ON s.school_id = $1 AND s.site_id = p.site_id
  LEFT JOIN catalog.teacher_homepage_decisions reserved
    ON reserved.school_id = $1 AND reserved.action = 'bind' AND reserved.teacher_id = p.auto_teacher_id AND reserved.site_id <> p.site_id
  CROSS JOIN LATERAL (
    SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'teacher_id', x.id, 'name', x.name, 'department_id', x.department_id,
      'department', x.department, 'title', x.title
    ) ORDER BY x.id), '[]'::jsonb) AS items
    FROM (
      SELECT o.id, o.name, o.department_id, d.name AS department, left(o.data->'object'->>'biography', 512) AS title
      FROM catalog.objects o
      LEFT JOIN catalog.objects d ON d.id = o.department_id AND d.kind = 'department' AND d.school_id = $1
      WHERE o.id = ANY(p.candidate_ids) AND o.school_id = $1
        AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
        AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
      ORDER BY o.id LIMIT 100
    ) x
  ) candidates
)
SELECT jsonb_build_object(
  'revision', COALESCE((SELECT revision FROM state), 0),
  'total', (SELECT count(*) FROM filtered),
  'items', COALESCE((SELECT jsonb_agg(item ORDER BY site_id) FROM items), '[]'::jsonb)
)::jsonb AS page;

-- name: ReadTeacherReviewsPage :one
WITH state AS (SELECT rs.revision FROM catalog.teacher_homepage_review_state rs WHERE rs.school_id = $1),
matches AS (
  SELECT td.homepage_site_id AS site_id, td.teacher_id
  FROM catalog.teacher_directory td
  JOIN catalog.objects o ON o.id = td.teacher_id AND o.school_id = td.school_id
  WHERE td.school_id = $1 AND td.homepage_site_id <> ''
    AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
    AND td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))
), filtered AS (
  SELECT o.id, o.name, o.department_id, d.name AS department, m.site_id AS matched_site_id
  FROM catalog.objects o
  LEFT JOIN catalog.objects d ON d.id = o.department_id AND d.kind = 'department' AND d.school_id = $1
  LEFT JOIN matches m ON m.teacher_id = o.id
  WHERE EXISTS(SELECT 1 FROM state) AND o.school_id = $1
    AND o.kind = 'teacher' AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
    AND NOT EXISTS (SELECT 1 FROM catalog.redirects r WHERE r.alias_id = o.id)
    AND ($2::text = 'all' OR m.site_id IS NULL)
    AND ($3::text = '' OR strpos(lower(o.id), lower($3::text)) > 0 OR strpos(lower(o.name), lower($3::text)) > 0 OR strpos(lower(d.name), lower($3::text)) > 0)
), page AS (
  SELECT * FROM filtered f WHERE f.id > $4::text ORDER BY f.id LIMIT $5::integer
), items AS (
  SELECT p.id, jsonb_build_object(
    'teacher_id', p.id, 'name', p.name, 'department_id', p.department_id,
    'department', p.department, 'title', left(o.data->'object'->>'biography', 512),
    'matched_site_id', COALESCE(p.matched_site_id, ''),
    'reason', CASE
      WHEN p.matched_site_id IS NOT NULL THEN ''
      WHEN reserved.site_id IS NOT NULL AND (bound.site_id IS NULL OR bound.reason = 'site_unavailable') THEN 'site_unavailable'
      WHEN tr.teacher_id IS NULL THEN 'awaiting_snapshot'
      WHEN tr.reason <> '' THEN tr.reason
      WHEN EXISTS (
        SELECT 1 FROM catalog.teacher_homepage_sites s
        JOIN catalog.teacher_homepage_decisions d ON d.school_id = s.school_id AND d.site_id = s.site_id AND d.action IN ('bind', 'reject')
        WHERE s.school_id = $1 AND s.site_id = ANY(tr.candidate_ids) AND s.auto_teacher_id = p.id
      ) THEN 'manual_conflict'
      ELSE 'snapshot_changed' END,
    'candidate_count', COALESCE(tr.candidate_count, 0), 'candidates', candidates.items
  ) AS item
  FROM page p
  JOIN catalog.objects o ON o.id = p.id AND o.school_id = $1
  LEFT JOIN catalog.teacher_homepage_teachers tr ON tr.teacher_id = p.id AND tr.school_id = $1
  LEFT JOIN catalog.teacher_homepage_decisions reserved
    ON reserved.school_id = $1 AND reserved.action = 'bind' AND reserved.teacher_id = p.id
  LEFT JOIN catalog.teacher_homepage_sites bound ON bound.school_id = $1 AND bound.site_id = reserved.site_id
  CROSS JOIN LATERAL (
    SELECT COALESCE(jsonb_agg(jsonb_build_object(
      'site_id', x.site_id, 'name', x.name, 'unit', x.unit, 'present', x.present
    ) ORDER BY x.site_id), '[]'::jsonb) AS items
    FROM (
      SELECT s.site_id, s.name, s.unit, s.reason <> 'site_unavailable' AS present
      FROM catalog.teacher_homepage_sites s
      WHERE s.school_id = $1 AND s.site_id = ANY(tr.candidate_ids)
      ORDER BY s.site_id LIMIT 100
    ) x
  ) candidates
)
SELECT jsonb_build_object(
  'revision', COALESCE((SELECT revision FROM state), 0),
  'total', (SELECT count(*) FROM filtered),
  'items', COALESCE((SELECT jsonb_agg(item ORDER BY id) FROM items), '[]'::jsonb)
)::jsonb AS page;

-- name: GetCachedTeacherAvatar :one
SELECT digest, (CASE WHEN $2::boolean THEN data END)::bytea AS data
FROM catalog.teacher_avatar_cache
WHERE source_digest = $1;

-- name: HasCachedTeacherAvatar :one
SELECT EXISTS(SELECT 1 FROM catalog.teacher_avatar_cache WHERE source_digest = $1)::boolean AS exists;

-- name: EvictOldestTeacherAvatarIfAtCapacity :exec
DELETE FROM catalog.teacher_avatar_cache
WHERE source_digest = (
  SELECT c1.source_digest FROM catalog.teacher_avatar_cache c1 ORDER BY c1.created_at, c1.source_digest LIMIT 1
)
AND (SELECT count(*) FROM catalog.teacher_avatar_cache) >= $1::bigint;

-- name: InsertCachedTeacherAvatar :exec
INSERT INTO catalog.teacher_avatar_cache(source_digest, digest, data) VALUES($1, $2, $3);

-- name: TakeTeacherImageSignatureCounter :one
INSERT INTO catalog.teacher_image_signature_limits AS l(scope, identity_hash, window_start, issued)
VALUES($1, $2, date_trunc('minute', transaction_timestamp()), 1)
ON CONFLICT(scope, identity_hash) DO UPDATE SET
  window_start = EXCLUDED.window_start,
  issued = CASE WHEN l.window_start < EXCLUDED.window_start THEN 1 ELSE l.issued + 1 END
WHERE l.window_start < EXCLUDED.window_start OR (l.window_start = EXCLUDED.window_start AND l.issued < $3)
RETURNING issued;

-- name: GetTeacherImageSignatureRetryAfter :one
SELECT LEAST(60, GREATEST(1, CEIL(EXTRACT(EPOCH FROM date_trunc('minute', now()) + interval '1 minute' - clock_timestamp()))))::integer AS seconds;

-- name: PruneTeacherImageSignatureLimits :exec
DELETE FROM catalog.teacher_image_signature_limits
WHERE ctid IN (
  SELECT l.ctid FROM catalog.teacher_image_signature_limits l
  WHERE l.window_start < now() - interval '1 minute'
  ORDER BY l.window_start
  LIMIT $1
  FOR UPDATE SKIP LOCKED
);

-- name: GetDueTeacherImagePublication :one
SELECT kind, school, owner_id, digest
FROM catalog.teacher_image_publications
WHERE next_check <= now()
ORDER BY next_check
LIMIT 1;

-- name: PostponeTeacherImagePublication :exec
UPDATE catalog.teacher_image_publications
SET next_check = now() + interval '60 seconds'
WHERE class = $1 AND digest = $2 AND kind = $3 AND school = $4 AND owner_id = $5;

-- name: DeleteTeacherImagePublication :exec
DELETE FROM catalog.teacher_image_publications
WHERE class = $1 AND digest = $2 AND kind = $3 AND school = $4 AND owner_id = $5;

-- name: ScheduleTeacherImageObjectCheckNow :exec
UPDATE catalog.teacher_image_objects SET next_check = now() WHERE class = $1 AND digest = $2;

-- name: GetDueTeacherImageObject :one
SELECT class, digest FROM catalog.teacher_image_objects WHERE next_check <= now() ORDER BY next_check LIMIT 1;

-- name: GetTeacherImageObjectState :one
SELECT
  o.has_delivery,
  o.copy_pending,
  EXISTS(SELECT 1 FROM catalog.teacher_image_publications p WHERE p.class = o.class AND p.digest = o.digest)::boolean AS has_links
FROM catalog.teacher_image_objects o
WHERE o.class = $1 AND o.digest = $2;

-- name: IsAvatarImageRetainedExternal :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_homepage_photos p1 WHERE p1.photo_id = $1 AND p1.data IS NULL
  UNION ALL SELECT 1 FROM catalog.teacher_avatar_cache c1 WHERE c1.digest = $1 AND c1.data IS NULL
  UNION ALL SELECT 1 FROM catalog.teacher_homepage_override_photos op1 WHERE op1.photo_id = $1 AND op1.data IS NULL
  UNION ALL SELECT 1 FROM catalog.teacher_homepage_request_photos rp1 WHERE rp1.photo_id = $1 AND rp1.data IS NULL
)::boolean AS retained;

-- name: IsBodyImageRetainedExternal :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_homepage_body_images bi WHERE bi.image_id = $1 AND bi.data IS NULL
)::boolean AS retained;

-- name: UpsertTeacherImagePurge :exec
INSERT INTO catalog.teacher_image_purges(class, digest)
VALUES($1, $2)
ON CONFLICT(class, digest) DO UPDATE SET queued_at = now(), job_id = '';

-- name: UpdateTeacherImageObjectAfterCheck :exec
UPDATE catalog.teacher_image_objects
SET next_check = now() + interval '60 seconds', has_delivery = $3, copy_pending = false
WHERE class = $1 AND digest = $2;

-- name: DeleteTeacherImageObject :exec
DELETE FROM catalog.teacher_image_objects WHERE class = $1 AND digest = $2;

-- name: GetOldestTeacherImagePurgeJob :one
SELECT job_id FROM catalog.teacher_image_purges ORDER BY queued_at LIMIT 1;

-- name: ClaimTeacherImagePurgesForJob :many
SELECT (class || '/' || digest)::text AS path
FROM catalog.teacher_image_purges
WHERE job_id = $1
ORDER BY queued_at, class, digest
LIMIT $2
FOR UPDATE SKIP LOCKED;

-- name: DeleteTeacherImagePurgesByPaths :exec
DELETE FROM catalog.teacher_image_purges WHERE (class || '/' || digest) = ANY($1::text[]);

-- name: UpdateTeacherImagePurgesJobByPaths :exec
UPDATE catalog.teacher_image_purges SET job_id = $2, queued_at = now() WHERE (class || '/' || digest) = ANY($1::text[]);

-- name: LockImageAdvisory :exec
SELECT pg_advisory_xact_lock(hashtextextended($1::text, 3));

-- name: RegisterTeacherImageObject :exec
INSERT INTO catalog.teacher_image_objects(class, digest) VALUES($1, $2) ON CONFLICT DO NOTHING;

-- name: GetTeacherImageObjectDelivery :one
SELECT has_delivery FROM catalog.teacher_image_objects WHERE class = $1 AND digest = $2;

-- name: MarkTeacherImageCopyPending :exec
UPDATE catalog.teacher_image_objects SET copy_pending = true WHERE class = $1 AND digest = $2;

-- name: MarkTeacherImageDelivered :exec
UPDATE catalog.teacher_image_objects SET has_delivery = true, copy_pending = false WHERE class = $1 AND digest = $2;

-- name: InsertTeacherImagePublication :exec
INSERT INTO catalog.teacher_image_publications(class, digest, kind, school, owner_id)
VALUES($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: IsRequestPortraitVisible :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_homepage_request_photos p
  JOIN catalog.teacher_homepage_requests r ON r.id = p.request_id
  WHERE r.school_id = $1 AND r.id = $2 AND p.photo_id = $3
    AND (r.retention_due_at IS NULL OR r.retention_due_at > (CURRENT_TIMESTAMP AT TIME ZONE 'UTC'))
)::boolean AS visible;

-- name: IsDirectoryPortraitCached :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_avatar_cache WHERE source_digest = $1 AND digest = $2
)::boolean AS visible;

-- name: RecheckTeacherImagePublications :exec
UPDATE catalog.teacher_image_publications
SET next_check = '-infinity'
WHERE school = $1 AND ($2::text = '' OR owner_id = $2::text) AND kind <> 'request-portrait';

-- name: LoadBodyImageInlineData :one
SELECT data FROM catalog.teacher_homepage_body_images WHERE image_id = $1;

-- name: LoadSitePortraitInlineData :one
SELECT data FROM catalog.teacher_homepage_photos WHERE school_id = $1 AND site_id = $2 AND photo_id = $3;

-- name: LoadOverridePortraitInlineData :one
SELECT data FROM catalog.teacher_homepage_override_photos WHERE school_id = $1 AND teacher_id = $2 AND photo_id = $3;

-- name: LoadRequestPortraitInlineData :one
SELECT p.data
FROM catalog.teacher_homepage_request_photos p
JOIN catalog.teacher_homepage_requests r ON r.id = p.request_id
WHERE r.school_id = $1 AND p.request_id = $2 AND p.photo_id = $3;

-- name: ClaimNextSitePortraitForMigrate :one
SELECT ctid::text AS tid, photo_id AS digest, data FROM catalog.teacher_homepage_photos WHERE ($1::boolean AND data IS NULL) OR (NOT $1::boolean AND data IS NOT NULL) LIMIT 1 FOR UPDATE;

-- name: UpdateSitePortraitDataByTID :exec
UPDATE catalog.teacher_homepage_photos SET data = $1 WHERE ctid = $2::text::tid;

-- name: ClaimNextOverridePortraitForMigrate :one
SELECT ctid::text AS tid, photo_id AS digest, data FROM catalog.teacher_homepage_override_photos WHERE ($1::boolean AND data IS NULL) OR (NOT $1::boolean AND data IS NOT NULL) LIMIT 1 FOR UPDATE;

-- name: UpdateOverridePortraitDataByTID :exec
UPDATE catalog.teacher_homepage_override_photos SET data = $1 WHERE ctid = $2::text::tid;

-- name: ClaimNextRequestPortraitForMigrate :one
SELECT ctid::text AS tid, photo_id AS digest, data FROM catalog.teacher_homepage_request_photos WHERE ($1::boolean AND data IS NULL) OR (NOT $1::boolean AND data IS NOT NULL) LIMIT 1 FOR UPDATE;

-- name: UpdateRequestPortraitDataByTID :exec
UPDATE catalog.teacher_homepage_request_photos SET data = $1 WHERE ctid = $2::text::tid;

-- name: ClaimNextAvatarCacheForMigrate :one
SELECT ctid::text AS tid, digest, data FROM catalog.teacher_avatar_cache WHERE ($1::boolean AND data IS NULL) OR (NOT $1::boolean AND data IS NOT NULL) LIMIT 1 FOR UPDATE;

-- name: UpdateAvatarCacheDataByTID :exec
UPDATE catalog.teacher_avatar_cache SET data = $1 WHERE ctid = $2::text::tid;

-- name: ClaimNextBodyImageForMigrate :one
SELECT ctid::text AS tid, image_id AS digest, data FROM catalog.teacher_homepage_body_images WHERE ($1::boolean AND data IS NULL) OR (NOT $1::boolean AND data IS NOT NULL) LIMIT 1 FOR UPDATE;

-- name: UpdateBodyImageDataByTID :exec
UPDATE catalog.teacher_homepage_body_images SET data = $1 WHERE ctid = $2::text::tid;

-- name: CheckPortraitExclusionSame :one
SELECT (site_ids = $3::text[])::boolean AS same
FROM catalog.teacher_portrait_exclusions
WHERE school_id = $1 AND digest = $2;

-- name: CheckPortraitExclusionExactSites :one
SELECT (
  ARRAY(SELECT s.site_id FROM catalog.teacher_homepage_sites s WHERE s.school_id = $1 AND s.photo_id = $2 ORDER BY s.site_id COLLATE "C") = $3::text[]
  AND ARRAY(SELECT p.site_id FROM catalog.teacher_homepage_photos p WHERE p.school_id = $1 AND p.photo_id = $2 ORDER BY p.site_id COLLATE "C") = $3::text[]
)::boolean AS exact;

-- name: InsertPortraitExclusion :exec
INSERT INTO catalog.teacher_portrait_exclusions(school_id, digest, site_ids) VALUES($1, $2, $3);

-- name: ClearExcludedSitePhotosOnSites :execrows
UPDATE catalog.teacher_homepage_sites SET photo_id = '' WHERE school_id = $1 AND photo_id = $2 AND site_id = ANY($3::text[]);

-- name: DeleteExcludedSitePhotos :execrows
DELETE FROM catalog.teacher_homepage_photos WHERE school_id = $1 AND photo_id = $2 AND site_id = ANY($3::text[]);

-- name: GetTeacherRefreshByID :one
SELECT data FROM catalog.teacher_refresh_runs WHERE id = $1
UNION ALL
SELECT data FROM catalog.replays WHERE key = 'teacher-refresh-result:' || $1;

-- name: GetLatestTeacherRefresh :one
SELECT data FROM catalog.teacher_refresh_runs WHERE school_id = $1 ORDER BY position DESC LIMIT 1;

-- name: GetLastTeacherRefreshBodyImageQuota :one
SELECT data FROM catalog.teacher_refresh_runs
WHERE school_id = $1 AND status = 'succeeded' AND data ? 'body_image_quota_exceeded'
ORDER BY position DESC
LIMIT 1;

-- name: GetActiveTeacherRefresh :one
SELECT data FROM catalog.teacher_refresh_runs WHERE status IN ('queued', 'running') LIMIT 1;

-- name: IsTeacherRefreshQueueFull :one
SELECT (
  NOT EXISTS(SELECT 1 FROM catalog.teacher_refresh_runs r1 WHERE r1.id = $1)
  AND EXISTS(SELECT 1 FROM catalog.teacher_refresh_runs r2 OFFSET 9999)
)::boolean AS full;

-- name: UpsertTeacherRefreshRun :exec
INSERT INTO catalog.teacher_refresh_runs(id, school_id, status, requested_at, data)
VALUES($1, $2, $3, $4, $5)
ON CONFLICT(id) DO UPDATE SET status = excluded.status, data = excluded.data;

-- name: GetTeacherUnmatchedSnapshotDigestCheck :one
SELECT revision, (digest = md5($2::jsonb::text))::boolean AS same
FROM catalog.teacher_unmatched_snapshots
WHERE school_id = $1;

-- name: DeleteTeacherUnmatchedSites :exec
DELETE FROM catalog.teacher_unmatched_sites WHERE school_id = $1;

-- name: InsertTeacherUnmatchedSites :exec
INSERT INTO catalog.teacher_unmatched_sites(school_id, site_id, reason, data)
SELECT $1, item->>'site_id', item->>'reason', item
FROM jsonb_array_elements($2::jsonb) item;

-- name: UpsertTeacherUnmatchedSnapshot :exec
INSERT INTO catalog.teacher_unmatched_snapshots(school_id, revision, observed_at, digest)
VALUES($1, $2, $3, md5($4::jsonb::text))
ON CONFLICT(school_id) DO UPDATE SET revision = excluded.revision, observed_at = excluded.observed_at, digest = excluded.digest;

-- name: GetTeacherUnmatchedSnapshotMeta :one
SELECT revision, observed_at FROM catalog.teacher_unmatched_snapshots WHERE school_id = $1;

-- name: GetTeacherUnmatchedReasonCounts :one
SELECT COALESCE(jsonb_object_agg(reason, n), '{}'::jsonb)::jsonb AS counts
FROM (SELECT reason, count(*) AS n FROM catalog.teacher_unmatched_sites WHERE school_id = $1 GROUP BY reason) x;

-- name: ListTeacherUnmatchedSitesNoQuery :many
SELECT data FROM catalog.teacher_unmatched_sites
WHERE school_id = $1 AND ($2::text = '' OR reason = $2::text) AND site_id > $3::text
ORDER BY site_id
LIMIT $4;

-- name: CountTeacherUnmatchedSitesWithQuery :one
SELECT count(*)::bigint AS total
FROM catalog.teacher_unmatched_sites
WHERE school_id = $1 AND ($2::text = '' OR reason = $2::text)
  AND (strpos(lower(COALESCE(data->>'name', '')), lower($3::text)) > 0 OR strpos(lower(COALESCE(data->>'unit', '')), lower($3::text)) > 0);

-- name: ListTeacherUnmatchedSitesWithQuery :many
SELECT data FROM catalog.teacher_unmatched_sites
WHERE school_id = $1 AND ($2::text = '' OR reason = $2::text)
  AND (strpos(lower(COALESCE(data->>'name', '')), lower($3::text)) > 0 OR strpos(lower(COALESCE(data->>'unit', '')), lower($3::text)) > 0)
  AND site_id > $4::text
ORDER BY site_id
LIMIT $5;

-- name: PruneTeacherRefreshRuns :execrows
WITH removed AS (
  DELETE FROM catalog.teacher_refresh_runs WHERE id IN (
    SELECT r.id FROM catalog.teacher_refresh_runs r
    WHERE r.status IN ('succeeded', 'failed', 'timed_out') AND r.requested_at < $1
      AND r.id NOT IN (SELECT DISTINCT ON (r2.school_id) r2.id FROM catalog.teacher_refresh_runs r2 ORDER BY r2.school_id, r2.position DESC)
    ORDER BY r.requested_at, r.id
    LIMIT $2
    FOR UPDATE OF r SKIP LOCKED
  ) RETURNING id, data
)
INSERT INTO catalog.replays(key, data)
SELECT 'teacher-refresh-result:' || id, data FROM removed;

-- name: GetTeacherRefreshSchedule :one
SELECT COALESCE(saved.revision, 0)::bigint AS revision, saved.updated_at, COALESCE(saved.policy, '{}'::jsonb)::jsonb AS policy
FROM catalog.objects o
LEFT JOIN catalog.teacher_refresh_schedules saved ON saved.school_id = o.id
WHERE o.id = $1 AND o.kind = 'school' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false);

-- name: SaveTeacherRefreshSchedule :execrows
INSERT INTO catalog.teacher_refresh_schedules AS current(school_id, revision, updated_at, policy)
SELECT o.id, $2, $3, $4::jsonb
FROM catalog.objects o
LEFT JOIN catalog.teacher_refresh_schedules saved ON saved.school_id = o.id
WHERE o.id = $1 AND o.kind = 'school' AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND COALESCE(saved.revision, 0) = $2::bigint - 1
ON CONFLICT(school_id) DO UPDATE SET
  revision = excluded.revision,
  updated_at = excluded.updated_at,
  policy = excluded.policy
WHERE current.revision = excluded.revision - 1;

-- name: HasTeacherRefreshScheduledInMonth :one
SELECT EXISTS(
  SELECT 1 FROM catalog.teacher_refresh_runs
  WHERE school_id = $1 AND requested_at >= $2 AND requested_at < $3 AND data->>'trigger' = 'scheduled'
)::boolean AS exists;
