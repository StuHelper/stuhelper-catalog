-- +goose Up
SET LOCAL TRANSACTION ISOLATION LEVEL READ COMMITTED;
LOCK TABLE catalog.outbox IN ACCESS EXCLUSIVE MODE;

CREATE TABLE IF NOT EXISTS catalog.outbox_events (
 seq bigint GENERATED ALWAYS AS IDENTITY UNIQUE NOT NULL,
 id uuid PRIMARY KEY DEFAULT pg_catalog.uuidv7(),
 topic text NOT NULL,
 aggregate_id text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 payload jsonb NOT NULL,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','delivering','delivered','dead_letter')),
 attempts integer NOT NULL DEFAULT 0,
 first_failed_at timestamptz,
 next_attempt_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 lease_owner text,
 lease_until timestamptz,
 sent_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX IF NOT EXISTS outbox_ready ON catalog.outbox_events (next_attempt_at, seq) WHERE status IN ('pending','delivering');
CREATE INDEX IF NOT EXISTS outbox_aggregate_order ON catalog.outbox_events (aggregate_id, seq) WHERE status IN ('pending','delivering','dead_letter');
CREATE INDEX IF NOT EXISTS catalog_outbox_events_pending ON catalog.outbox_events ((payload->>'source') COLLATE "C", (payload->>'subject') COLLATE "C", ((payload->'data'->>'revision')::bigint), (payload->>'id') COLLATE "C") WHERE sent_at IS NULL AND status IN ('pending', 'delivering');
CREATE INDEX IF NOT EXISTS catalog_outbox_events_envelope_id ON catalog.outbox_events ((payload->>'id'));
CREATE INDEX IF NOT EXISTS catalog_outbox_events_sent ON catalog.outbox_events (sent_at, seq) WHERE sent_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS discovery_outbox_events_proof ON catalog.outbox_events (aggregate_id, revision, sent_at) WHERE topic = 'catalog.discovery.v1';

CREATE TABLE IF NOT EXISTS catalog.inbox_receipts (
 event_id uuid PRIMARY KEY,
 aggregate_key text NOT NULL,
 revision bigint NOT NULL CHECK (revision > 0),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE TABLE IF NOT EXISTS catalog.inbox_revisions (
 aggregate_key text PRIMARY KEY,
 revision bigint NOT NULL CHECK (revision > 0)
);

REVOKE ALL ON TABLE catalog.outbox_events, catalog.inbox_receipts, catalog.inbox_revisions FROM PUBLIC;

DROP TRIGGER IF EXISTS capture_view_segment ON catalog.outbox;
DROP TRIGGER IF EXISTS capture_discovery_delivery ON catalog.outbox;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.capture_view_segment() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    state catalog.activity_calendar%ROWTYPE;
    snapshot jsonb := NEW.payload->'data';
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
    IF NEW.topic <> (CASE WHEN state.beijing THEN 'discovery.activity.v2' ELSE 'discovery.activity.v1' END) THEN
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

    event_at := regexp_replace(NEW.payload->>'time', '([.][0-9]{6})[0-9]+', '\1')::timestamptz;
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.seed_view_segments(cutover_at timestamptz) RETURNS void
LANGUAGE sql SET search_path = pg_catalog AS $$
    WITH events AS MATERIALIZED (
        SELECT payload->>'subject' AS id, (payload->'data'->>'revision')::bigint AS revision,
               (payload->'data'->'metrics'->>'views')::bigint AS views,
               regexp_replace(payload->>'time', '([.][0-9]{6})[0-9]+', '\1')::timestamptz AS event_at
        FROM catalog.outbox_events
        WHERE topic = 'discovery.activity.v1'
    ), proven AS (
        SELECT b.id, (e.event_at AT TIME ZONE 'Asia/Shanghai')::date > b.day AS late,
               e.views - CASE WHEN e.revision = 1 THEN 0 ELSE COALESCE(
                   (h.data->'metrics'->>'views')::bigint, prev.views,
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
               id, revision, data FROM history
    )
    INSERT INTO catalog.outbox_events(topic, aggregate_id, revision, payload, status, next_attempt_at, created_at)
    SELECT
        CASE WHEN to_beijing THEN 'discovery.activity.v2' ELSE 'discovery.activity.v1' END,
        id,
        GREATEST(revision, 1),
        jsonb_build_object('specversion', '1.0', 'id', event_id, 'source', 'catalog',
            'type', CASE WHEN to_beijing THEN 'discovery.activity.v2' ELSE 'discovery.activity.v1' END,
            'subject', id, 'time', statement_timestamp(), 'data', data),
        'pending',
        statement_timestamp(),
        statement_timestamp()
    FROM envelopes
$$;
-- +goose StatementEnd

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
    LOCK TABLE catalog.activity_buckets, catalog.activity_history, catalog.outbox_events IN SHARE ROW EXCLUSIVE MODE;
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
    DELETE FROM catalog.outbox_events WHERE sent_at IS NULL
      AND topic = CASE WHEN to_beijing THEN 'discovery.activity.v1' ELSE 'discovery.activity.v2' END;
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

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.capture_discovery_delivery() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
 IF NEW.topic = 'catalog.discovery.v1' AND NEW.sent_at IS NOT NULL AND NEW.payload#>>'{data,visible}' = 'false' THEN
   INSERT INTO catalog.discovery_delivery_evidence(id, revision, delivered_at)
   VALUES (NEW.aggregate_id, NEW.revision, NEW.sent_at) ON CONFLICT DO NOTHING;
 END IF;
 RETURN NEW;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.maintain_discovery_history(p_limit integer) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE pos catalog.discovery_scan; item record; successor record; observed timestamptz; observed_basis text; committed timestamptz; n integer := 0;
BEGIN
 IF p_limit IS NULL OR p_limit NOT BETWEEN 1 AND 100 THEN RAISE EXCEPTION 'invalid limit' USING ERRCODE='22023'; END IF;
 SELECT * INTO pos FROM catalog.discovery_scan WHERE singleton FOR UPDATE SKIP LOCKED;
 IF NOT FOUND THEN RETURN; END IF;
 FOR item IN SELECT id, revision, recorded_xid, retention_at, retention_basis, data->>'visible' AS visible
   FROM catalog.discovery_history WHERE (id COLLATE "C", revision) > (pos.after_id, pos.after_revision)
   ORDER BY id COLLATE "C", revision LIMIT p_limit FOR UPDATE
 LOOP
  n := n + 1; pos.after_id := item.id; pos.after_revision := item.revision;
  IF item.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - item.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(item.recorded_xid::xid);
    IF committed IS NOT NULL AND committed <= item.retention_at THEN
      UPDATE catalog.discovery_history SET retention_at = committed, retention_basis = 'history_commit' WHERE id = item.id AND revision = item.revision;
    END IF;
  END IF;
  IF item.visible = 'false' THEN
    INSERT INTO catalog.discovery_delivery_evidence(id, revision, delivered_at)
     SELECT item.id, item.revision, e.sent_at FROM catalog.outbox_events e
     WHERE e.topic = 'catalog.discovery.v1' AND e.aggregate_id = item.id
       AND e.revision = item.revision AND e.payload#>>'{data,visible}' = 'false' AND e.sent_at IS NOT NULL
     LIMIT 1 ON CONFLICT DO NOTHING;
    CONTINUE;
  END IF;
  SELECT recorded_xid, retention_at, retention_basis INTO successor FROM catalog.discovery_history
   WHERE id = item.id AND revision > item.revision ORDER BY revision LIMIT 1;
  IF NOT FOUND THEN CONTINUE; END IF;
  observed := successor.retention_at; observed_basis := successor.retention_basis;
  IF observed_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
    AND pg_current_xact_id()::text::numeric - successor.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
    committed := pg_xact_commit_timestamp(successor.recorded_xid::xid);
    IF committed IS NOT NULL THEN observed := committed; END IF;
  END IF;
  IF observed + interval '90 days' > statement_timestamp() OR EXISTS(
    SELECT 1 FROM catalog.discovery_holds WHERE id = item.id AND revision = item.revision AND until_at > statement_timestamp()) THEN CONTINUE; END IF;
  DELETE FROM catalog.discovery_history WHERE id = item.id AND revision = item.revision;
  DELETE FROM catalog.discovery_delivery_evidence WHERE id = item.id AND revision = item.revision AND NOT sealed;
 END LOOP;
 UPDATE catalog.discovery_scan SET after_id = CASE WHEN n < p_limit THEN '' ELSE pos.after_id END,
  after_revision = CASE WHEN n < p_limit THEN 0 ELSE pos.after_revision END WHERE singleton;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.seal_discovery_retirement(p_id text, p_revision bigint) RETURNS boolean
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE h catalog.discovery_history; observed timestamptz; committed timestamptz;
BEGIN
 SELECT * INTO h FROM catalog.discovery_history WHERE id = p_id AND revision = p_revision FOR UPDATE;
 IF NOT FOUND THEN RETURN EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision AND sealed); END IF;
 observed := h.retention_at;
 IF h.retention_basis = 'first_observed' AND current_setting('track_commit_timestamp') = 'on'
   AND pg_current_xact_id()::text::numeric - h.recorded_xid::text::numeric BETWEEN 0 AND 2147483647 THEN
   committed := pg_xact_commit_timestamp(h.recorded_xid::xid);
   observed := COALESCE(committed, observed);
 END IF;
 IF h.data->>'visible' IS DISTINCT FROM 'false' OR observed + interval '90 days' > statement_timestamp()
  OR NOT EXISTS(SELECT 1 FROM catalog.discovery_delivery_evidence WHERE id = p_id AND revision = p_revision)
  OR EXISTS(SELECT 1 FROM catalog.discovery_history WHERE id = p_id AND revision < p_revision)
  OR EXISTS(SELECT 1 FROM catalog.outbox_events WHERE topic = 'catalog.discovery.v1' AND aggregate_id = p_id AND sent_at IS NULL)
  OR EXISTS(SELECT 1 FROM catalog.discovery_holds WHERE id = p_id AND revision = p_revision AND until_at > statement_timestamp())
  OR EXISTS(SELECT 1 FROM catalog.projection_documents WHERE id = p_id) OR EXISTS(SELECT 1 FROM catalog.objects WHERE id = p_id)
  THEN RETURN false; END IF;
 UPDATE catalog.discovery_delivery_evidence SET sealed = true WHERE id = p_id AND revision = p_revision;
 DELETE FROM catalog.discovery_history WHERE id = p_id AND revision = p_revision;
 RETURN true;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION catalog.capture_view_segment(), catalog.seed_view_segments(timestamptz), catalog.project_view_segments(boolean), catalog.use_beijing_activity_days(boolean), catalog.capture_discovery_delivery(), catalog.maintain_discovery_history(integer), catalog.seal_discovery_retirement(text, bigint) FROM PUBLIC;

-- +goose StatementBegin
DO $$
DECLARE
 collision_count bigint;
BEGIN
 SELECT count(*) INTO collision_count
 FROM catalog.outbox o
 JOIN catalog.outbox_events e ON e.id = (
  CASE
   WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
   ELSE (
    substr(md5('catalog.outbox:' || o.id), 1, 8) || '-' ||
    substr(md5('catalog.outbox:' || o.id), 9, 4) || '-5' ||
    substr(md5('catalog.outbox:' || o.id), 14, 3) || '-8' ||
    substr(md5('catalog.outbox:' || o.id), 18, 3) || '-' ||
    substr(md5('catalog.outbox:' || o.id), 21, 12)
   )::uuid
  END
 )
 WHERE e.topic IS DISTINCT FROM COALESCE(NULLIF(o.data->>'type', ''), 'catalog.legacy.v1')
    OR e.aggregate_id IS DISTINCT FROM COALESCE(NULLIF(o.data->>'subject', ''), o.id)
    OR e.revision IS DISTINCT FROM (
     CASE
      WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
      THEN (o.data#>>'{data,revision}')::bigint
      ELSE 1
     END
    )
    OR e.payload IS DISTINCT FROM (CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END);
 IF collision_count > 0 THEN
  RAISE EXCEPTION 'catalog.outbox migration UUID collision detected (% rows)', collision_count;
 END IF;
END $$;
-- +goose StatementEnd

INSERT INTO catalog.outbox_events (id, topic, aggregate_id, revision, payload, status, sent_at, created_at)
SELECT
 CASE
  WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
  ELSE (
   substr(md5('catalog.outbox:' || o.id), 1, 8) || '-' ||
   substr(md5('catalog.outbox:' || o.id), 9, 4) || '-5' ||
   substr(md5('catalog.outbox:' || o.id), 14, 3) || '-8' ||
   substr(md5('catalog.outbox:' || o.id), 18, 3) || '-' ||
   substr(md5('catalog.outbox:' || o.id), 21, 12)
  )::uuid
 END,
 COALESCE(NULLIF(o.data->>'type', ''), 'catalog.legacy.v1'),
 COALESCE(NULLIF(o.data->>'subject', ''), o.id),
 CASE
  WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
  THEN (o.data#>>'{data,revision}')::bigint
  ELSE 1
 END,
 CASE WHEN o.data ? 'id' THEN o.data ELSE o.data || jsonb_build_object('id', o.id) END,
 CASE WHEN o.sent_at IS NOT NULL THEN 'delivered' ELSE 'pending' END,
 o.sent_at,
 COALESCE(NULLIF(regexp_replace(o.data->>'time', '([.][0-9]{6})[0-9]+', '\1'), '')::timestamptz, clock_timestamp())
FROM catalog.outbox o
ORDER BY
 (o.sent_at IS NULL) ASC,
 COALESCE(o.sent_at, 'epoch'::timestamptz) ASC,
 CASE
  WHEN COALESCE(o.data#>>'{data,revision}', '') ~ '^[0-9]+$' AND (o.data#>>'{data,revision}')::bigint > 0
  THEN (o.data#>>'{data,revision}')::bigint
  ELSE 1
 END ASC,
 COALESCE(NULLIF(o.data->>'subject', ''), o.id) COLLATE "C" ASC,
 o.id COLLATE "C" ASC
ON CONFLICT (id) DO NOTHING;

-- +goose StatementBegin
DO $$
DECLARE
 missing_count bigint;
BEGIN
 SELECT count(*) INTO missing_count
 FROM catalog.outbox o
 WHERE NOT EXISTS (
  SELECT 1 FROM catalog.outbox_events e
  WHERE e.id = (
   CASE
    WHEN o.id ~* '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN o.id::uuid
    ELSE (
     substr(md5('catalog.outbox:' || o.id), 1, 8) || '-' ||
     substr(md5('catalog.outbox:' || o.id), 9, 4) || '-5' ||
     substr(md5('catalog.outbox:' || o.id), 14, 3) || '-8' ||
     substr(md5('catalog.outbox:' || o.id), 18, 3) || '-' ||
     substr(md5('catalog.outbox:' || o.id), 21, 12)
    )::uuid
   END
  )
 );
 IF missing_count > 0 THEN
  RAISE EXCEPTION 'catalog.outbox migration left % rows unmigrated', missing_count;
 END IF;
END $$;
-- +goose StatementEnd

DROP TRIGGER IF EXISTS capture_view_segment ON catalog.outbox_events;
CREATE TRIGGER capture_view_segment AFTER INSERT ON catalog.outbox_events FOR EACH ROW
 WHEN (NEW.topic IN ('discovery.activity.v1', 'discovery.activity.v2'))
 EXECUTE FUNCTION catalog.capture_view_segment();

DROP TRIGGER IF EXISTS capture_discovery_delivery ON catalog.outbox_events;
CREATE TRIGGER capture_discovery_delivery AFTER UPDATE OF sent_at ON catalog.outbox_events FOR EACH ROW
 WHEN (OLD.sent_at IS NULL AND NEW.sent_at IS NOT NULL)
 EXECUTE FUNCTION catalog.capture_discovery_delivery();

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION catalog.prune_delivered_outbox(p_before timestamptz, p_limit integer)
RETURNS bigint LANGUAGE sql SECURITY DEFINER SET search_path = pg_catalog AS $$
 WITH due AS (
  SELECT id FROM catalog.outbox_events
  WHERE status = 'delivered' AND sent_at IS NOT NULL AND sent_at < p_before
  ORDER BY sent_at, seq
  LIMIT least(greatest(p_limit, 0), 1000)
  FOR UPDATE SKIP LOCKED
 ),
 removed AS (
  DELETE FROM catalog.outbox_events t USING due WHERE t.id = due.id RETURNING 1
 )
 SELECT count(*) FROM removed
$$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION catalog.prune_delivered_outbox(timestamptz, integer) FROM PUBLIC;

DROP TABLE catalog.outbox;
