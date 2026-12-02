CREATE OR REPLACE FUNCTION catalog.projection_discovery_teachers(ver bigint)
RETURNS TABLE(course_id text, teacher_ids jsonb)
LANGUAGE sql STABLE SET search_path=pg_catalog AS $$
 SELECT r.course_id,jsonb_agg(DISTINCT r.teacher_id COLLATE "C" ORDER BY r.teacher_id COLLATE "C")
 FROM catalog.projection_relations r
 JOIN catalog.projection_objects teacher ON teacher.version=r.version AND teacher.id=r.teacher_id
 WHERE r.version=ver AND teacher.kind='teacher' AND teacher.visible
 GROUP BY r.course_id
$$;

-- Completed generations contain the source relations needed to fill the new
-- field before Search's initial rebuild. Existing event IDs and receipts stay
-- intact. Incomplete generations are rebuilt under the new format.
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
