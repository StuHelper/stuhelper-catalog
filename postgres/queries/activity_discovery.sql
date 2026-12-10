-- name: ListPendingOutbox :many
SELECT e.payload FROM catalog.outbox_events AS e
WHERE e.sent_at IS NULL
  AND e.status IN ('pending', 'delivering')
  AND (
    (e.status = 'pending' AND e.next_attempt_at <= clock_timestamp())
    OR (e.status = 'delivering' AND e.lease_until IS NOT NULL AND e.lease_until <= clock_timestamp())
  )
  AND NOT ((e.payload->>'subject') = ANY(COALESCE($2::text[], ARRAY[]::text[])))
  AND NOT EXISTS (
    SELECT 1
    FROM catalog.outbox_events AS prior
    WHERE prior.aggregate_id = e.aggregate_id
      AND prior.seq < e.seq
      AND prior.status IN ('pending', 'delivering', 'dead_letter')
      AND NOT (
        (prior.status = 'pending' AND prior.next_attempt_at <= clock_timestamp())
        OR (prior.status = 'delivering' AND prior.lease_until IS NOT NULL AND prior.lease_until <= clock_timestamp())
      )
  )
ORDER BY (e.payload->>'source') COLLATE "C", (e.payload->>'subject') COLLATE "C", ((e.payload->'data'->>'revision')::bigint), (e.payload->>'id') COLLATE "C"
LIMIT $1;

-- name: ConfirmOutboxByEnvelopeID :execrows
UPDATE catalog.outbox_events
SET status = 'delivered',
    sent_at = COALESCE(sent_at, now()),
    lease_owner = NULL,
    lease_until = NULL
WHERE ((payload->>'id') = $1::text OR id::text = $1::text)
  AND (status <> 'delivering' OR lease_until IS NULL OR lease_until <= clock_timestamp());

-- name: PruneSentOutbox :one
SELECT catalog.prune_delivered_outbox($1::timestamptz, $2::integer)::bigint AS deleted;

-- name: CountPendingOutbox :one
SELECT count(*)::bigint FROM catalog.outbox_events WHERE sent_at IS NULL;

-- name: NotifyChannel :exec
SELECT pg_notify($1::text, '');

-- name: InsertDiscoveryHistory :exec
INSERT INTO catalog.discovery_history(id, revision, data) VALUES($1, $2, $3);

-- name: ListProjectedDiscoveryCurrent :many
SELECT (CASE WHEN p.school_id IS NULL OR NOT (d.data ? 'teacher_ids') THEN d.data ELSE
  jsonb_set(d.data, '{teacher_ids}', COALESCE((
    SELECT jsonb_agg(teachers.id ORDER BY teachers.pos)
    FROM jsonb_array_elements_text(d.data->'teacher_ids') WITH ORDINALITY AS teachers(id, pos)
    WHERE teachers.id <> ALL(p.verified_teachers_unavailable_ids)
  ), '[]'::jsonb)) END)::jsonb AS data
FROM catalog.projection_heads h
JOIN catalog.projection_documents d ON d.version = h.version
JOIN catalog.projection_objects o ON o.version = d.version AND o.id = d.id
LEFT JOIN catalog.projection_pending p ON p.school_id = h.school_id AND cardinality(p.verified_teachers_unavailable_ids) > 0
WHERE h.school_id = $1
  AND d.id = ANY($2::text[])
  AND (d.data->>'visible')::boolean
  AND o.visible
  AND (o.kind <> 'teacher' OR (
    (o.teaching OR o.id NOT IN (SELECT unnest(homepage_revoked_ids) FROM catalog.projection_pending WHERE cardinality(homepage_revoked_ids) > 0))
    AND o.id NOT IN (SELECT unnest(verified_teachers_unavailable_ids) FROM catalog.projection_pending WHERE cardinality(verified_teachers_unavailable_ids) > 0)
  ))
ORDER BY d.id COLLATE "C";

-- name: ListSourceDiscoveryCurrent :many
SELECT h.data
FROM catalog.objects o
CROSS JOIN LATERAL (SELECT dh.data FROM catalog.discovery_history dh WHERE dh.id = o.id ORDER BY dh.revision DESC LIMIT 1) h
WHERE o.id = ANY($1::text[])
  AND o.school_id = $2
  AND o.id = catalog.canonical(o.id)
  AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
  AND (h.data->>'visible')::boolean
  AND (
    $3::boolean = false
    OR o.kind <> 'teacher'
    OR EXISTS(
      SELECT 1 FROM catalog.teacher_directory td
      WHERE td.teacher_id = o.id AND td.school_id = o.school_id
        AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
    )
  )
ORDER BY o.id COLLATE "C";

-- name: ListTeacherDiscoverySyncAll :many
SELECT
  (o.data->'object')::jsonb AS object_data,
  catalog.canonical(o.id)::text AS canonical_id,
  EXISTS(
    SELECT 1 FROM catalog.teacher_directory td
    WHERE td.teacher_id = o.id AND td.school_id = o.school_id
      AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
  )::boolean AS marked,
  COALESCE(h.revision, 0)::bigint AS last_revision,
  h.data AS prev_data
FROM catalog.objects o
LEFT JOIN LATERAL (SELECT dh.revision, dh.data FROM catalog.discovery_history dh WHERE dh.id = o.id ORDER BY dh.revision DESC LIMIT 1) h ON true
WHERE o.school_id = $1 AND o.kind = 'teacher'
ORDER BY o.id COLLATE "C";

-- name: ListTeacherDiscoverySyncByIDs :many
SELECT
  (o.data->'object')::jsonb AS object_data,
  catalog.canonical(o.id)::text AS canonical_id,
  EXISTS(
    SELECT 1 FROM catalog.teacher_directory td
    WHERE td.teacher_id = o.id AND td.school_id = o.school_id
      AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
  )::boolean AS marked,
  COALESCE(h.revision, 0)::bigint AS last_revision,
  h.data AS prev_data
FROM catalog.objects o
LEFT JOIN LATERAL (SELECT dh.revision, dh.data FROM catalog.discovery_history dh WHERE dh.id = o.id ORDER BY dh.revision DESC LIMIT 1) h ON true
WHERE o.school_id = $1 AND o.kind = 'teacher'
  AND o.id IN (SELECT catalog.canonical(u.id) FROM unnest($2::text[]) u(id) UNION SELECT u.id FROM unnest($2::text[]) u(id))
ORDER BY o.id COLLATE "C";

-- name: GetDiscoveryRetentionEpoch :one
SELECT revision FROM catalog.discovery_retention WHERE singleton;

-- name: ListDiscoverySnapshot :many
SELECT data FROM (
  SELECT DISTINCT ON (id COLLATE "C") id, data
  FROM catalog.discovery_history
  WHERE id COLLATE "C" > $2::text COLLATE "C"
    AND pg_visible_in_snapshot(recorded_xid, $1::text::pg_snapshot)
  ORDER BY id COLLATE "C", revision DESC
) latest
ORDER BY id COLLATE "C"
LIMIT $3;

-- name: MaintainDiscoveryHistory :exec
SELECT catalog.maintain_discovery_history($1::integer);

-- name: ClaimDiscoveryRetirements :many
SELECT object_id::text, object_revision::bigint, already_sealed::boolean FROM catalog.claim_discovery_retirements($1::integer);

-- name: SealDiscoveryRetirement :one
SELECT catalog.seal_discovery_retirement($1::text, $2::bigint)::boolean AS sealed;

-- name: AcknowledgeDiscoveryRetirement :exec
SELECT catalog.ack_discovery_retirement($1::text, $2::bigint);

-- name: GetCurrentDiscoveryRevision :one
SELECT revision FROM catalog.discovery_history WHERE id = $1 ORDER BY revision DESC LIMIT 1;

-- name: GetProjectedDiscoveryRevision :one
SELECT (d.data->>'revision')::bigint AS revision
FROM catalog.projection_documents d
JOIN catalog.projection_heads h ON h.version = d.version
WHERE d.id = $1
ORDER BY (d.data->>'revision')::bigint DESC
LIMIT 1;

-- name: UpsertActivityBucketDelta :one
INSERT INTO catalog.activity_buckets(id, kind, target_id, school_id, day, first_count, second_count, revision, visible)
VALUES($1, $2, $3, $4, $5::date, $6, $7, 1, false)
ON CONFLICT(id) DO UPDATE SET
  first_count = catalog.activity_buckets.first_count + EXCLUDED.first_count,
  second_count = catalog.activity_buckets.second_count + EXCLUDED.second_count,
  revision = catalog.activity_buckets.revision + 1
RETURNING first_count, second_count, revision;

-- name: UpdateActivityBucketData :exec
UPDATE catalog.activity_buckets SET visible = $2, data = $3 WHERE id = $1;

-- name: InsertActivityHistory :exec
INSERT INTO catalog.activity_history(id, revision, day, data) VALUES($1, $2, $3::date, $4);

-- name: GetActivityBucket :one
SELECT data FROM catalog.activity_buckets WHERE id = $1;

-- name: GetActivityRetentionEpoch :one
SELECT revision FROM catalog.activity_retention WHERE singleton;

-- name: ListActivitySnapshot :many
SELECT data FROM (
  SELECT DISTINCT ON(id COLLATE "C") id, data
  FROM catalog.activity_history
  WHERE day >= $1::date
    AND day < $2::date
    AND id COLLATE "C" > $3::text COLLATE "C"
    AND pg_visible_in_snapshot(recorded_xid, $4::text::pg_snapshot)
  ORDER BY id COLLATE "C", revision DESC
) latest
ORDER BY id COLLATE "C"
LIMIT $5;

-- name: PruneActivityHistory :execrows
DELETE FROM catalog.activity_history
WHERE (id, revision) IN (
  SELECT h.id, h.revision
  FROM catalog.activity_history h
  JOIN catalog.activity_buckets b ON b.id = h.id
  WHERE h.day < $1::date AND h.revision < b.revision
  ORDER BY h.day, h.id, h.revision
  LIMIT $2
);

-- name: GetViewDayKey :one
SELECT key FROM catalog.view_day_keys WHERE day = $1::date;

-- name: UpsertViewDayKey :one
INSERT INTO catalog.view_day_keys(day, key) VALUES($1::date, $2)
ON CONFLICT(day) DO UPDATE SET key = catalog.view_day_keys.key
RETURNING key;

-- name: HasRecordedViewSource :one
SELECT EXISTS(
  SELECT 1 FROM catalog.view_dedup
  WHERE digest = $1 AND day = $2::date
    AND day >= (SELECT before_day FROM catalog.view_retention WHERE singleton)
    AND catalog.canonical($3::text) = $3::text
)::boolean AS exists;

-- name: HasRecordedViewProjected :one
SELECT EXISTS(
  SELECT 1 FROM catalog.view_dedup
  WHERE digest = $1 AND day = $2::date
    AND day >= (SELECT before_day FROM catalog.view_retention WHERE singleton)
    AND COALESCE(
      (SELECT a.canonical_id FROM catalog.projection_heads h JOIN catalog.projection_aliases a ON a.version = h.version WHERE h.school_id = $4::text AND a.alias_id = $3::text),
      catalog.canonical($3::text)
    ) = $3::text
)::boolean AS exists;

-- name: CanonicalProjectedID :one
SELECT COALESCE(
  (SELECT a.canonical_id FROM catalog.projection_heads h JOIN catalog.projection_aliases a ON a.version = h.version WHERE h.school_id = $1::text AND a.alias_id = $2::text),
  catalog.canonical($2::text)
)::text AS id;

-- name: LockObjectForShare :one
SELECT id FROM catalog.objects WHERE id = $1 FOR SHARE;

-- name: LockProjectionHeadForShare :one
SELECT school_id FROM catalog.projection_heads WHERE school_id = $1 FOR SHARE;

-- name: LockProjectedVisibleObjectForShare :one
SELECT h.school_id
FROM catalog.projection_heads h
JOIN catalog.projection_objects p ON p.version = h.version
WHERE h.school_id = $1 AND p.id = $2 AND p.visible
FOR SHARE OF h;

-- name: GetViewRetentionBeforeDay :one
SELECT before_day FROM catalog.view_retention WHERE singleton;

-- name: InsertViewDedup :execrows
INSERT INTO catalog.view_dedup(digest, day) VALUES($1, $2::date) ON CONFLICT DO NOTHING;

-- name: AdvanceViewRetention :exec
UPDATE catalog.view_retention SET before_day = GREATEST(before_day, $1::date) WHERE singleton;

-- name: PruneViewDedup :execrows
DELETE FROM catalog.view_dedup
WHERE (digest, day) IN (
  SELECT d.digest, d.day FROM catalog.view_dedup d
  WHERE d.day < $1::date
  ORDER BY d.day, d.digest
  LIMIT $2
);

-- name: PruneViewKeys :execrows
DELETE FROM catalog.view_day_keys
WHERE day IN (
  SELECT k.day FROM catalog.view_day_keys k
  WHERE k.day < $1::date
  ORDER BY k.day
  LIMIT $2
);

-- name: ListActivityBucketsVisibilityMismatch :many
SELECT id, day FROM catalog.activity_buckets
WHERE kind = $1 AND target_id = $2
  AND visible <> ($3::boolean AND first_count > 0)
  AND id COLLATE "C" > $4::text COLLATE "C"
ORDER BY id COLLATE "C"
LIMIT 100;

-- name: ListProjectedActivityVisibilityMismatch :many
SELECT
  b.id, b.kind, b.target_id, b.day,
  EXISTS(SELECT 1 FROM catalog.projection_objects o WHERE o.version = $2 AND o.id = b.target_id AND o.kind = b.kind AND o.visible)::boolean AS target_visible
FROM catalog.activity_buckets b
WHERE b.school_id = $1
  AND b.visible <> (
    EXISTS(SELECT 1 FROM catalog.projection_objects o WHERE o.version = $2 AND o.id = b.target_id AND o.kind = b.kind AND o.visible)
    AND (b.first_count > 0 OR b.second_count > 0)
  )
  AND b.id COLLATE "C" > $3::text COLLATE "C"
ORDER BY b.id COLLATE "C"
LIMIT 100;

-- name: ListTeacherActivityVisibilityMismatchAll :many
SELECT
  b.id, b.target_id, b.day,
  EXISTS(
    SELECT 1 FROM catalog.objects o
    WHERE o.id = b.target_id AND o.school_id = $1 AND o.kind = 'teacher'
      AND o.id = catalog.canonical(o.id)
      AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
      AND EXISTS(
        SELECT 1 FROM catalog.teacher_directory td
        WHERE td.teacher_id = o.id AND td.school_id = o.school_id
          AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
      )
  )::boolean AS target_visible
FROM catalog.activity_buckets b
WHERE b.school_id = $1 AND b.kind = 'teacher'
  AND b.visible <> (
    EXISTS(
      SELECT 1 FROM catalog.objects o
      WHERE o.id = b.target_id AND o.school_id = $1 AND o.kind = 'teacher'
        AND o.id = catalog.canonical(o.id)
        AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
        AND EXISTS(
          SELECT 1 FROM catalog.teacher_directory td
          WHERE td.teacher_id = o.id AND td.school_id = o.school_id
            AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
        )
    )
    AND (b.first_count > 0 OR b.second_count > 0)
  )
  AND b.id COLLATE "C" > $2::text COLLATE "C"
ORDER BY b.id COLLATE "C"
LIMIT 100;

-- name: ListTeacherActivityVisibilityMismatchByIDs :many
SELECT
  b.id, b.target_id, b.day,
  EXISTS(
    SELECT 1 FROM catalog.objects o
    WHERE o.id = b.target_id AND o.school_id = $1 AND o.kind = 'teacher'
      AND o.id = catalog.canonical(o.id)
      AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
      AND EXISTS(
        SELECT 1 FROM catalog.teacher_directory td
        WHERE td.teacher_id = o.id AND td.school_id = o.school_id
          AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
      )
  )::boolean AS target_visible
FROM catalog.activity_buckets b
WHERE b.school_id = $1 AND b.kind = 'teacher'
  AND b.target_id IN (SELECT catalog.canonical(u.id) FROM unnest($3::text[]) u(id) UNION SELECT u.id FROM unnest($3::text[]) u(id))
  AND b.visible <> (
    EXISTS(
      SELECT 1 FROM catalog.objects o
      WHERE o.id = b.target_id AND o.school_id = $1 AND o.kind = 'teacher'
        AND o.id = catalog.canonical(o.id)
        AND NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)
        AND EXISTS(
          SELECT 1 FROM catalog.teacher_directory td
          WHERE td.teacher_id = o.id AND td.school_id = o.school_id
            AND (td.teaching OR td.verified_homepage OR (td.official AND (td.homepage_manual OR (td.matched_name = o.name AND td.matched_department_id = o.department_id))))
        )
    )
    AND (b.first_count > 0 OR b.second_count > 0)
  )
  AND b.id COLLATE "C" > $2::text COLLATE "C"
ORDER BY b.id COLLATE "C"
LIMIT 100;
