-- name: ProjectionBuildStep01 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
projection_source AS NOT MATERIALIZED (
-- Inline this school-scoped relation into each build stage. The planner can
-- discard unused left joins because each redirect has a unique alias_id.
SELECT o.id,o.school_id,o.kind,o.name,o.data,o.department_id AS source_department_id,
 o.term_id AS source_term_id,o.class_id AS source_class_id,
 COALESCE(department_ref.canonical_id,o.department_id) AS department_id,
 COALESCE(category_ref.canonical_id,o.category_id) AS category_id,
 COALESCE(nature_ref.canonical_id,o.nature_id) AS nature_id,
 COALESCE(course_ref.canonical_id,o.course_id) AS course_id,
 COALESCE(term_ref.canonical_id,o.term_id) AS term_id,
 COALESCE(term_course_ref.canonical_id,o.term_course_id) AS term_course_id,
 COALESCE(class_ref.canonical_id,o.class_id) AS class_id,
 COALESCE(teacher_ref.canonical_id,o.teacher_id) AS teacher_id,
 -- Stored objects normally carry the same references in columns and JSON.
 -- Resolve JSON-only historical differences with the public canonical lookup.
 (o.data->'object'||jsonb_build_object(
 'course_id',CASE WHEN COALESCE(o.data->'object'->>'course_id','')=o.course_id THEN COALESCE(course_ref.canonical_id,o.course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'course_id','')) END,
 'teacher_id',CASE WHEN COALESCE(o.data->'object'->>'teacher_id','')=o.teacher_id THEN COALESCE(teacher_ref.canonical_id,o.teacher_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'teacher_id','')) END,
 'term_course_id',CASE WHEN COALESCE(o.data->'object'->>'term_course_id','')=o.term_course_id THEN COALESCE(term_course_ref.canonical_id,o.term_course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'term_course_id','')) END,
 'class_id',CASE WHEN COALESCE(o.data->'object'->>'class_id','')=o.class_id THEN COALESCE(class_ref.canonical_id,o.class_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'class_id','')) END)) AS public_data
FROM catalog.objects o
LEFT JOIN catalog.redirects department_ref ON department_ref.alias_id=o.department_id
LEFT JOIN catalog.redirects category_ref ON category_ref.alias_id=o.category_id
LEFT JOIN catalog.redirects nature_ref ON nature_ref.alias_id=o.nature_id
LEFT JOIN catalog.redirects course_ref ON course_ref.alias_id=o.course_id
LEFT JOIN catalog.redirects term_ref ON term_ref.alias_id=o.term_id
LEFT JOIN catalog.redirects term_course_ref ON term_course_ref.alias_id=o.term_course_id
LEFT JOIN catalog.redirects class_ref ON class_ref.alias_id=o.class_id
LEFT JOIN catalog.redirects teacher_ref ON teacher_ref.alias_id=o.teacher_id
WHERE o.school_id=$1 AND NOT COALESCE((o.data->'object'->>'inactive')::boolean,false)
AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id=o.id)
)
INSERT INTO catalog.projection_objects(version,id,school_id,kind,name,department_id,category_id,nature_id,term_key,official,verified_homepage,data)
SELECT $2,o.id,o.school_id,o.kind,o.name,o.department_id,o.category_id,o.nature_id,
 COALESCE(t.sort_key,0),COALESCE(td.official AND (td.homepage_manual OR (td.matched_name=o.name AND td.matched_department_id=o.source_department_id)),false),
 COALESCE(td.verified_homepage,false),
 o.public_data-'term_order_key'-'latest_term_id'
FROM projection_source o
LEFT JOIN catalog.term_orders t ON t.id=o.id AND t.school_id=o.school_id
LEFT JOIN catalog.teacher_directory td ON td.teacher_id=o.id AND td.school_id=o.school_id
WHERE o.kind IN('school','department','category','nature','term','course','teacher');

-- name: ProjectionBuildStep02 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
projection_source AS NOT MATERIALIZED (
-- Inline this school-scoped relation into each build stage. The planner can
-- discard unused left joins because each redirect has a unique alias_id.
SELECT o.id,o.school_id,o.kind,o.name,o.data,o.department_id AS source_department_id,
 o.term_id AS source_term_id,o.class_id AS source_class_id,
 COALESCE(department_ref.canonical_id,o.department_id) AS department_id,
 COALESCE(category_ref.canonical_id,o.category_id) AS category_id,
 COALESCE(nature_ref.canonical_id,o.nature_id) AS nature_id,
 COALESCE(course_ref.canonical_id,o.course_id) AS course_id,
 COALESCE(term_ref.canonical_id,o.term_id) AS term_id,
 COALESCE(term_course_ref.canonical_id,o.term_course_id) AS term_course_id,
 COALESCE(class_ref.canonical_id,o.class_id) AS class_id,
 COALESCE(teacher_ref.canonical_id,o.teacher_id) AS teacher_id,
 -- Stored objects normally carry the same references in columns and JSON.
 -- Resolve JSON-only historical differences with the public canonical lookup.
 (o.data->'object'||jsonb_build_object(
 'course_id',CASE WHEN COALESCE(o.data->'object'->>'course_id','')=o.course_id THEN COALESCE(course_ref.canonical_id,o.course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'course_id','')) END,
 'teacher_id',CASE WHEN COALESCE(o.data->'object'->>'teacher_id','')=o.teacher_id THEN COALESCE(teacher_ref.canonical_id,o.teacher_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'teacher_id','')) END,
 'term_course_id',CASE WHEN COALESCE(o.data->'object'->>'term_course_id','')=o.term_course_id THEN COALESCE(term_course_ref.canonical_id,o.term_course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'term_course_id','')) END,
 'class_id',CASE WHEN COALESCE(o.data->'object'->>'class_id','')=o.class_id THEN COALESCE(class_ref.canonical_id,o.class_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'class_id','')) END)) AS public_data
FROM catalog.objects o
LEFT JOIN catalog.redirects department_ref ON department_ref.alias_id=o.department_id
LEFT JOIN catalog.redirects category_ref ON category_ref.alias_id=o.category_id
LEFT JOIN catalog.redirects nature_ref ON nature_ref.alias_id=o.nature_id
LEFT JOIN catalog.redirects course_ref ON course_ref.alias_id=o.course_id
LEFT JOIN catalog.redirects term_ref ON term_ref.alias_id=o.term_id
LEFT JOIN catalog.redirects term_course_ref ON term_course_ref.alias_id=o.term_course_id
LEFT JOIN catalog.redirects class_ref ON class_ref.alias_id=o.class_id
LEFT JOIN catalog.redirects teacher_ref ON teacher_ref.alias_id=o.teacher_id
WHERE o.school_id=$1 AND NOT COALESCE((o.data->'object'->>'inactive')::boolean,false)
AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id=o.id)
),
eligible_terms AS MATERIALIZED (
 SELECT id,term_key FROM catalog.projection_objects WHERE version=$2 AND kind='term' AND term_key>=$3
), term_inputs AS (
 SELECT id AS source_id,id,term_key FROM eligible_terms
 UNION ALL SELECT r.alias_id,t.id,t.term_key FROM eligible_terms t JOIN catalog.redirects r ON r.canonical_id=t.id
)
INSERT INTO catalog.projection_objects(version,id,school_id,kind,name,department_id,category_id,nature_id,course_id,term_id,term_key,visible,data)
SELECT $2,o.id,o.school_id,o.kind,o.name,
 COALESCE(NULLIF(o.department_id,''),co.department_id),
 COALESCE(NULLIF(o.category_id,''),co.category_id),
 COALESCE(NULLIF(o.nature_id,''),co.nature_id),co.id,tm.id,tm.term_key,true,
 o.public_data
FROM projection_source o
JOIN catalog.projection_objects co ON co.version=$2 AND co.id=o.course_id AND co.kind='course'
JOIN term_inputs tm ON tm.source_id=o.source_term_id
WHERE o.kind='term_course';

-- name: ProjectionBuildStep03 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects co SET visible=true WHERE co.version=$2 AND co.kind='course'
AND EXISTS(SELECT 1 FROM catalog.projection_objects tc WHERE tc.version=$2 AND tc.kind='term_course' AND tc.course_id=co.id);

-- name: ProjectionBuildStep04 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
DELETE FROM catalog.projection_objects WHERE version=$2 AND kind='course' AND NOT visible;

-- name: ProjectionBuildStep05 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects co SET term_key=latest.term_key,data=co.data||jsonb_build_object('latest_term_id',latest.term_id)
FROM (SELECT DISTINCT ON(course_id) course_id,term_id,term_key FROM catalog.projection_objects
 WHERE version=$2 AND kind='term_course' ORDER BY course_id,term_key DESC,term_id) latest
WHERE co.version=$2 AND co.id=latest.course_id AND co.kind='course';

-- name: ProjectionBuildStep06 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
projection_source AS NOT MATERIALIZED (
-- Inline this school-scoped relation into each build stage. The planner can
-- discard unused left joins because each redirect has a unique alias_id.
SELECT o.id,o.school_id,o.kind,o.name,o.data,o.department_id AS source_department_id,
 o.term_id AS source_term_id,o.class_id AS source_class_id,
 COALESCE(department_ref.canonical_id,o.department_id) AS department_id,
 COALESCE(category_ref.canonical_id,o.category_id) AS category_id,
 COALESCE(nature_ref.canonical_id,o.nature_id) AS nature_id,
 COALESCE(course_ref.canonical_id,o.course_id) AS course_id,
 COALESCE(term_ref.canonical_id,o.term_id) AS term_id,
 COALESCE(term_course_ref.canonical_id,o.term_course_id) AS term_course_id,
 COALESCE(class_ref.canonical_id,o.class_id) AS class_id,
 COALESCE(teacher_ref.canonical_id,o.teacher_id) AS teacher_id,
 -- Stored objects normally carry the same references in columns and JSON.
 -- Resolve JSON-only historical differences with the public canonical lookup.
 (o.data->'object'||jsonb_build_object(
 'course_id',CASE WHEN COALESCE(o.data->'object'->>'course_id','')=o.course_id THEN COALESCE(course_ref.canonical_id,o.course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'course_id','')) END,
 'teacher_id',CASE WHEN COALESCE(o.data->'object'->>'teacher_id','')=o.teacher_id THEN COALESCE(teacher_ref.canonical_id,o.teacher_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'teacher_id','')) END,
 'term_course_id',CASE WHEN COALESCE(o.data->'object'->>'term_course_id','')=o.term_course_id THEN COALESCE(term_course_ref.canonical_id,o.term_course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'term_course_id','')) END,
 'class_id',CASE WHEN COALESCE(o.data->'object'->>'class_id','')=o.class_id THEN COALESCE(class_ref.canonical_id,o.class_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'class_id','')) END)) AS public_data
FROM catalog.objects o
LEFT JOIN catalog.redirects department_ref ON department_ref.alias_id=o.department_id
LEFT JOIN catalog.redirects category_ref ON category_ref.alias_id=o.category_id
LEFT JOIN catalog.redirects nature_ref ON nature_ref.alias_id=o.nature_id
LEFT JOIN catalog.redirects course_ref ON course_ref.alias_id=o.course_id
LEFT JOIN catalog.redirects term_ref ON term_ref.alias_id=o.term_id
LEFT JOIN catalog.redirects term_course_ref ON term_course_ref.alias_id=o.term_course_id
LEFT JOIN catalog.redirects class_ref ON class_ref.alias_id=o.class_id
LEFT JOIN catalog.redirects teacher_ref ON teacher_ref.alias_id=o.teacher_id
WHERE o.school_id=$1 AND NOT COALESCE((o.data->'object'->>'inactive')::boolean,false)
AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id=o.id)
)
INSERT INTO catalog.projection_objects(version,id,school_id,kind,name,department_id,category_id,nature_id,course_id,term_id,term_course_id,term_key,visible,data)
SELECT $2,o.id,o.school_id,o.kind,o.name,
 COALESCE(NULLIF(o.department_id,''),tc.department_id),
 COALESCE(NULLIF(o.category_id,''),tc.category_id),
 COALESCE(NULLIF(o.nature_id,''),tc.nature_id),tc.course_id,tc.term_id,tc.id,tc.term_key,true,
 o.public_data
FROM projection_source o
JOIN catalog.projection_objects tc ON tc.version=$2 AND tc.id=o.term_course_id AND tc.kind='term_course'
WHERE o.kind='class';

-- name: ProjectionBuildStep07 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
projection_source AS NOT MATERIALIZED (
-- Inline this school-scoped relation into each build stage. The planner can
-- discard unused left joins because each redirect has a unique alias_id.
SELECT o.id,o.school_id,o.kind,o.name,o.data,o.department_id AS source_department_id,
 o.term_id AS source_term_id,o.class_id AS source_class_id,
 COALESCE(department_ref.canonical_id,o.department_id) AS department_id,
 COALESCE(category_ref.canonical_id,o.category_id) AS category_id,
 COALESCE(nature_ref.canonical_id,o.nature_id) AS nature_id,
 COALESCE(course_ref.canonical_id,o.course_id) AS course_id,
 COALESCE(term_ref.canonical_id,o.term_id) AS term_id,
 COALESCE(term_course_ref.canonical_id,o.term_course_id) AS term_course_id,
 COALESCE(class_ref.canonical_id,o.class_id) AS class_id,
 COALESCE(teacher_ref.canonical_id,o.teacher_id) AS teacher_id,
 -- Stored objects normally carry the same references in columns and JSON.
 -- Resolve JSON-only historical differences with the public canonical lookup.
 (o.data->'object'||jsonb_build_object(
 'course_id',CASE WHEN COALESCE(o.data->'object'->>'course_id','')=o.course_id THEN COALESCE(course_ref.canonical_id,o.course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'course_id','')) END,
 'teacher_id',CASE WHEN COALESCE(o.data->'object'->>'teacher_id','')=o.teacher_id THEN COALESCE(teacher_ref.canonical_id,o.teacher_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'teacher_id','')) END,
 'term_course_id',CASE WHEN COALESCE(o.data->'object'->>'term_course_id','')=o.term_course_id THEN COALESCE(term_course_ref.canonical_id,o.term_course_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'term_course_id','')) END,
 'class_id',CASE WHEN COALESCE(o.data->'object'->>'class_id','')=o.class_id THEN COALESCE(class_ref.canonical_id,o.class_id)
  ELSE catalog.canonical(COALESCE(o.data->'object'->>'class_id','')) END)) AS public_data
FROM catalog.objects o
LEFT JOIN catalog.redirects department_ref ON department_ref.alias_id=o.department_id
LEFT JOIN catalog.redirects category_ref ON category_ref.alias_id=o.category_id
LEFT JOIN catalog.redirects nature_ref ON nature_ref.alias_id=o.nature_id
LEFT JOIN catalog.redirects course_ref ON course_ref.alias_id=o.course_id
LEFT JOIN catalog.redirects term_ref ON term_ref.alias_id=o.term_id
LEFT JOIN catalog.redirects term_course_ref ON term_course_ref.alias_id=o.term_course_id
LEFT JOIN catalog.redirects class_ref ON class_ref.alias_id=o.class_id
LEFT JOIN catalog.redirects teacher_ref ON teacher_ref.alias_id=o.teacher_id
WHERE o.school_id=$1 AND NOT COALESCE((o.data->'object'->>'inactive')::boolean,false)
AND NOT EXISTS(SELECT 1 FROM catalog.redirects r WHERE r.alias_id=o.id)
),
eligible_classes AS MATERIALIZED (
 SELECT cl.id,cl.department_id,cl.category_id,cl.nature_id,cl.course_id,cl.term_id,cl.term_course_id,cl.term_key,
  cl.category_remapped,sports.class_id IS NOT NULL AS sports
 FROM catalog.projection_objects cl LEFT JOIN catalog.projection_sports_classes sports
 ON sports.version=cl.version AND sports.class_id=cl.id AND sports.reason=''
 WHERE cl.version=$2 AND cl.kind='class'
), class_inputs AS (
 SELECT id AS source_id,cl.* FROM eligible_classes cl
 UNION ALL SELECT r.alias_id,cl.* FROM eligible_classes cl JOIN catalog.redirects r ON r.canonical_id=cl.id
)
INSERT INTO catalog.projection_objects(version,id,school_id,kind,name,department_id,category_id,nature_id,course_id,term_id,term_course_id,class_id,teacher_id,term_key,visible,data)
SELECT $2,o.id,o.school_id,o.kind,o.name,cl.department_id,cl.category_id,cl.nature_id,cl.course_id,cl.term_id,cl.term_course_id,cl.id,
 CASE WHEN o.kind='assignment' THEN te.id ELSE '' END,cl.term_key,true,
 CASE WHEN cl.sports THEN
  (o.public_data-'sports_project_code')||jsonb_build_object('course_id',cl.course_id,'term_course_id',cl.term_course_id,'category_id',cl.category_id)
 WHEN cl.category_remapped THEN o.public_data||jsonb_build_object('category_id',cl.category_id)
 ELSE o.public_data END
FROM projection_source o
JOIN class_inputs cl ON cl.source_id=o.source_class_id
LEFT JOIN catalog.projection_objects te ON te.version=$2 AND te.id=o.teacher_id AND te.kind='teacher'
WHERE o.kind IN('assignment','schedule') AND (o.kind='schedule' OR te.id IS NOT NULL);

-- name: ProjectionBuildStep08 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects te SET teaching=true
WHERE te.version=$2 AND te.kind='teacher' AND EXISTS(SELECT 1 FROM catalog.projection_objects a
 WHERE a.version=$2 AND a.kind='assignment' AND a.teacher_id=te.id);

-- name: ProjectionBuildStep09 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects SET visible=true WHERE version=$2 AND kind='teacher' AND (teaching OR official OR verified_homepage);

-- name: ProjectionBuildStep10 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_variants(version,course_id,offering_id,class_id,term_id,term_key,department_id,category_id,nature_id,teacher_ids)
SELECT $2,tc.course_id,tc.id,COALESCE(cl.id,''),tc.term_id,tc.term_key,
 COALESCE(cl.department_id,tc.department_id),COALESCE(cl.category_id,tc.category_id),COALESCE(cl.nature_id,tc.nature_id),
 COALESCE(a.teachers,'{}'::text[])
FROM catalog.projection_objects tc
LEFT JOIN catalog.projection_objects cl ON cl.version=$2 AND cl.kind='class' AND cl.term_course_id=tc.id
LEFT JOIN (SELECT class_id,array_agg(DISTINCT teacher_id ORDER BY teacher_id) AS teachers
 FROM catalog.projection_objects WHERE version=$2 AND kind='assignment' GROUP BY class_id) a ON a.class_id=cl.id
WHERE tc.version=$2 AND tc.kind='term_course';

-- name: ProjectionBuildStep11 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_variants(version,course_id,offering_id,class_id,term_id,term_key,department_id,category_id,nature_id)
SELECT $2,id,'','','',0,department_id,category_id,nature_id
FROM catalog.projection_objects WHERE version=$2 AND kind='course' AND visible;

-- name: ProjectionBuildStep12 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_relations(version,course_id,teacher_id,term_id,offering_id)
SELECT DISTINCT $2,course_id,teacher_id,term_id,term_course_id FROM catalog.projection_objects WHERE version=$2 AND kind='assignment';

-- name: ProjectionBuildStep13 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_options(version,owner_kind,kind,id,name,count,term_key)
SELECT $2,'course',k.kind,o.id,o.name,count(DISTINCT v.course_id),o.term_key
FROM catalog.projection_variants v
CROSS JOIN LATERAL(VALUES('department',v.department_id),('category',v.category_id),('nature',v.nature_id),('term',v.term_id)) k(kind,id)
JOIN catalog.projection_objects o ON o.version=$2 AND o.id=k.id AND o.kind=k.kind
WHERE v.version=$2 GROUP BY k.kind,o.id,o.name,o.term_key;

-- name: ProjectionBuildStep14 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_options(version,owner_kind,kind,id,name,count)
SELECT $2,'teacher','department',d.id,d.name,count(*) FROM catalog.projection_objects te
JOIN catalog.projection_objects d ON d.version=$2 AND d.kind='department' AND d.id=te.department_id
WHERE te.version=$2 AND te.kind='teacher' AND te.visible GROUP BY d.id,d.name;

-- name: ProjectionBuildStep15 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects o SET visible=(kind='school' OR EXISTS(SELECT 1 FROM catalog.projection_options opt WHERE opt.version=$2 AND opt.id=o.id))
WHERE o.version=$2 AND o.kind IN('school','department','category','nature','term');

-- name: ProjectionBuildStep16 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
UPDATE catalog.projection_objects SET data=data || jsonb_build_object('term_order_key',term_key)
WHERE version=$2 AND kind='term' AND term_key>0;

-- name: ProjectionBuildStep17 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_aliases(version,alias_id,canonical_id)
SELECT $2,r.alias_id,COALESCE((SELECT canonical_id FROM catalog.projection_aliases a WHERE a.version=$2 AND a.alias_id=r.canonical_id),r.canonical_id) FROM catalog.redirects r JOIN catalog.objects o ON o.id=r.canonical_id AND o.school_id=$1 ON CONFLICT(version,alias_id) DO NOTHING;

-- name: ProjectionBuildStep18 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
counts AS (
 SELECT course_id AS id,count(DISTINCT offering_id) FILTER(WHERE offering_id<>'') AS offerings
 FROM catalog.projection_variants WHERE version=$2 GROUP BY course_id
), teachers AS (
 SELECT course_id AS id,count(DISTINCT teacher_id) AS n FROM catalog.projection_relations WHERE version=$2 GROUP BY course_id
), courses AS (
 SELECT teacher_id AS id,count(DISTINCT course_id) AS n,count(DISTINCT offering_id) AS offerings
 FROM catalog.projection_relations WHERE version=$2 GROUP BY teacher_id
), pairs AS (
 SELECT DISTINCT r.course_id,co.name AS course_name,r.teacher_id,te.name AS teacher_name
 FROM catalog.projection_relations r
 JOIN catalog.projection_objects co ON co.version=$2 AND co.id=r.course_id AND co.kind='course' AND co.visible
 JOIN catalog.projection_objects te ON te.version=$2 AND te.id=r.teacher_id AND te.kind='teacher' AND te.visible
 WHERE r.version=$2
), teacher_refs AS (
 SELECT course_id AS id,jsonb_agg(jsonb_build_object('id',teacher_id,'canonical_id',teacher_id,'kind','teacher','name',teacher_name) ORDER BY teacher_id) AS items
 FROM (SELECT course_id,teacher_id,teacher_name,row_number() OVER(PARTITION BY course_id ORDER BY teacher_id) AS rn FROM pairs) ranked
 WHERE rn<=20 GROUP BY course_id
), course_refs AS (
 SELECT teacher_id AS id,jsonb_agg(jsonb_build_object('id',course_id,'canonical_id',course_id,'kind','course','name',course_name) ORDER BY course_id) AS items
 FROM (SELECT teacher_id,course_id,course_name,row_number() OVER(PARTITION BY teacher_id ORDER BY course_id) AS rn FROM pairs) ranked
 WHERE rn<=20 GROUP BY teacher_id
), classifications AS (
 SELECT v.course_id,o.kind,jsonb_agg(DISTINCT o.data ORDER BY o.data) AS items
 FROM catalog.projection_variants v CROSS JOIN LATERAL(VALUES(v.category_id),(v.nature_id)) k(id)
 JOIN catalog.projection_objects o ON o.version=$2 AND o.id=k.id WHERE v.version=$2 GROUP BY v.course_id,o.kind
)
INSERT INTO catalog.projection_summaries(version,id,data)
SELECT $2,o.id,jsonb_build_object('object',o.data,'school',s.data,'department',d.data,
 'categories',COALESCE(ca.items,'[]'::jsonb),'natures',COALESCE(na.items,'[]'::jsonb),
 'courses',CASE WHEN o.kind='teacher' THEN COALESCE(cr.items,'[]'::jsonb) ELSE '[]'::jsonb END,
 'teachers',CASE WHEN o.kind='course' THEN COALESCE(tr.items,'[]'::jsonb) ELSE '[]'::jsonb END,
 'course_count',CASE WHEN o.kind='course' THEN CASE WHEN o.visible THEN 1 ELSE 0 END ELSE COALESCE(co.n,0) END,
 'teacher_count',CASE WHEN o.kind='teacher' THEN CASE WHEN o.teaching THEN 1 ELSE 0 END ELSE COALESCE(te.n,0) END,
 'offering_count',COALESCE(ct.offerings,co.offerings,0))
FROM catalog.projection_objects o
JOIN catalog.projection_objects s ON s.version=$2 AND s.id=$1 AND s.kind='school'
LEFT JOIN catalog.projection_objects d ON d.version=$2 AND d.id=o.department_id AND d.kind='department'
LEFT JOIN counts ct ON ct.id=o.id LEFT JOIN teachers te ON te.id=o.id LEFT JOIN courses co ON co.id=o.id
LEFT JOIN teacher_refs tr ON tr.id=o.id LEFT JOIN course_refs cr ON cr.id=o.id
LEFT JOIN classifications ca ON ca.course_id=o.id AND ca.kind='category'
LEFT JOIN classifications na ON na.course_id=o.id AND na.kind='nature'
WHERE o.version=$2 AND o.kind IN('course','teacher') AND o.visible;

-- name: ProjectionBuildStep19 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_documents(version,id,data)
SELECT $2,o.id,jsonb_build_object('target',jsonb_build_object('source','catalog','id',o.id,'kind',o.kind),
 'revision',$2,'title',CASE WHEN o.visible THEN o.name ELSE '' END,'school_id',o.school_id,'visible',o.visible,
 'code',CASE WHEN o.kind IN('school','course') AND o.visible THEN COALESCE(o.data->>'code','') ELSE '' END,
 'aliases',CASE WHEN o.kind IN('school','course') AND o.visible THEN o.data->'aliases' ELSE '[]'::jsonb END,
 'english_name',CASE WHEN o.kind='course' AND o.visible THEN COALESCE(o.data->>'english_name','') ELSE '' END,
 'former_codes',CASE WHEN o.kind='course' AND o.visible THEN COALESCE(o.data->'former_codes','[]'::jsonb) ELSE '[]'::jsonb END,
 'former_names',CASE WHEN o.kind='course' AND o.visible THEN COALESCE(o.data->'former_names','[]'::jsonb) ELSE '[]'::jsonb END,
 'ratings','[0,0,0,0,0]'::jsonb,'at',g.built_at)
 || CASE WHEN teachers.teacher_ids IS NOT NULL AND o.kind='course' AND o.visible
         THEN jsonb_build_object('teacher_ids',teachers.teacher_ids) ELSE '{}'::jsonb END
FROM catalog.projection_objects o JOIN catalog.projection_generations g ON g.version=$2
LEFT JOIN catalog.projection_discovery_teachers($2) teachers ON teachers.course_id=o.id
WHERE o.version=$2 AND o.kind IN('school','course','teacher');

-- name: ProjectionBuildStep20 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_documents(version,id,data)
SELECT $2,old.id,(old.data-'teacher_ids') || jsonb_build_object('revision',$2,'title','','visible',false,'code','','aliases','[]'::jsonb,'english_name','','former_codes','[]'::jsonb,'former_names','[]'::jsonb,'at',g.built_at)
FROM catalog.projection_heads h JOIN catalog.projection_documents old ON old.version=h.version
JOIN catalog.projection_generations g ON g.version=$2
WHERE h.school_id=$1 AND NOT EXISTS(SELECT 1 FROM catalog.projection_documents n WHERE n.version=$2 AND n.id=old.id);

-- name: ProjectionBuildStep21 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff),
offerings AS MATERIALIZED (
 SELECT tc.id,co.id AS course_id
 FROM catalog.objects tc
 LEFT JOIN catalog.redirects course_ref ON course_ref.alias_id=tc.course_id
 JOIN catalog.projection_objects co ON co.version=$2 AND co.kind='course' AND co.visible
  AND co.id=COALESCE(course_ref.canonical_id,tc.course_id)
 WHERE tc.kind='term_course' AND tc.school_id=$1
), classes AS MATERIALIZED (
 SELECT cl.id,tc.course_id
 FROM catalog.objects cl
 LEFT JOIN catalog.redirects offering_ref ON offering_ref.alias_id=cl.term_course_id
 JOIN offerings tc ON tc.id=COALESCE(offering_ref.canonical_id,cl.term_course_id)
 WHERE cl.kind='class' AND cl.school_id=$1
)
INSERT INTO catalog.projection_teaching_history(version,teacher_id,course_id)
SELECT DISTINCT $2,COALESCE(teacher_ref.canonical_id,a.teacher_id),cl.course_id
FROM catalog.objects a
LEFT JOIN catalog.redirects class_ref ON class_ref.alias_id=a.class_id
LEFT JOIN catalog.redirects teacher_ref ON teacher_ref.alias_id=a.teacher_id
JOIN classes cl ON cl.id=COALESCE(class_ref.canonical_id,a.class_id)
WHERE a.kind='assignment' AND a.school_id=$1;

-- name: ProjectionBuildStep22 :exec
WITH _projection_args AS (SELECT $1::text AS school, $2::bigint AS version, $3::integer AS cutoff)
INSERT INTO catalog.projection_teaching_history(version,teacher_id,course_id)
SELECT DISTINCT $2,r.teacher_id,r.course_id FROM catalog.projection_relations r
JOIN catalog.projection_objects co ON co.version=$2 AND co.id=r.course_id AND co.data->>'course_type'='sports_project'
WHERE r.version=$2 ON CONFLICT DO NOTHING;
