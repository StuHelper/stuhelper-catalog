package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"slices"
)

func (t *transaction) SummaryAliases(school, kind string) (map[string]string, error) {
	query := `SELECT r.alias_id,r.canonical_id FROM catalog.redirects r
 JOIN catalog.objects o ON o.id=r.canonical_id WHERE o.school_id=$1 AND o.kind=$2 ORDER BY r.alias_id LIMIT 100001`
	if t.projectionRead {
		query = `SELECT r.alias_id,r.canonical_id FROM catalog.projection_heads h JOIN catalog.projection_aliases r ON r.version=h.version
 JOIN catalog.projection_objects o ON o.version=h.version AND o.id=r.canonical_id WHERE h.school_id=$1 AND o.kind=$2 ORDER BY r.alias_id LIMIT 100001`
	}
	rows, err := t.tx.QueryContext(t.ctx, query, school, kind)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, canonical string
		if err := rows.Scan(&id, &canonical); err != nil {
			return nil, safe(err)
		}
		out[id] = canonical
		if len(out) > 100000 {
			return nil, c.ErrUnavailable
		}
	}
	return out, safe(rows.Err())
}

func (t *transaction) AliasesForTargets(school string, ids []string) (map[string][]string, error) {
	groups := make(map[string][]string, len(ids))
	for _, id := range ids {
		groups[id] = []string{id}
	}
	query := `SELECT canonical_id,alias_id FROM catalog.redirects WHERE canonical_id=ANY($1::text[])`
	args := []any{ids}
	if t.projectionRead {
		query = `SELECT r.canonical_id,r.alias_id FROM catalog.projection_heads h JOIN catalog.projection_aliases r ON r.version=h.version WHERE r.canonical_id=ANY($1::text[]) AND h.school_id=$2`
		args = append(args, school)
	}
	if c.TeacherMaintenanceRead(t.ctx) {
		// Maintenance lookup prefers source objects and falls back to the
		// school's active projection for objects absent from the source.
		query += ` UNION ALL SELECT r.canonical_id,r.alias_id
 FROM catalog.projection_heads h JOIN catalog.projection_aliases r ON r.version=h.version
 WHERE h.school_id=$2 AND r.canonical_id=ANY($1::text[])
 AND NOT EXISTS (SELECT 1 FROM catalog.objects o WHERE o.id=r.canonical_id)`
		args = append(args, school)
	}
	rows, e := t.tx.QueryContext(t.ctx, query+" ORDER BY 1,2 LIMIT 100001", args...)
	if e != nil {
		return nil, safe(e)
	}
	defer rows.Close()
	for rows.Next() {
		var canonical, alias string
		if e = rows.Scan(&canonical, &alias); e != nil {
			return nil, safe(e)
		}
		if canonical != alias {
			groups[canonical] = append(groups[canonical], alias)
		}
		if len(groups[canonical]) > 1000 {
			return nil, c.ErrUnavailable
		}
	}
	for _, group := range groups {
		slices.Sort(group)
	}
	return groups, safe(rows.Err())
}
