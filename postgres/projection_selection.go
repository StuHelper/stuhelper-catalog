package postgres

import (
	"strings"

	sq "github.com/Masterminds/squirrel"
	c "github.com/StuHelper/stuhelper-catalog"
)

func projectedCanonicalVersionExpr(version int64, id string) (string, []any, error) {
	subSQL, subArgs, err := sq.Select("canonical_id").
		From("catalog.projection_aliases").
		Where(sq.Eq{"version": version, "alias_id": id}).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	return "COALESCE((" + subSQL + "), ?::text)", append(subArgs, id), nil
}

func projectedCanonicalListExpr(version int64, ids []string) (string, []any, error) {
	subSQL, subArgs, err := sq.Select("DISTINCT COALESCE(a.canonical_id, u.id)").
		From("unnest(?::text[]) u(id)").
		LeftJoin("catalog.projection_aliases a ON a.version = ? AND a.alias_id = u.id", version).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	return "ARRAY(" + subSQL + ")", append([]any{ids}, subArgs...), nil
}

func projectedSelectionQuery(q c.DirectoryQuery, version int64, useHomepageRevocations bool) (string, []any, error) {
	baseBuilder := sq.Select("o.id", "o.name", "o.department_id", "o.category_id", "o.nature_id").
		From("catalog.projection_objects o").
		Where(sq.Eq{"o.version": version, "o.kind": q.Kind})
	if useHomepageRevocations {
		baseBuilder = baseBuilder.Where(projectedVisibleExpr("o"))
	} else {
		baseBuilder = baseBuilder.Where("o.visible")
	}
	if q.Query != "" {
		baseBuilder = baseBuilder.Where(sq.Expr("catalog.matches_query(o.data, ?)", q.Query))
	}
	if q.CreditsMin != nil {
		baseBuilder = baseBuilder.Where(sq.Expr("(o.data->>'credits') IS NOT NULL AND (o.data->>'credits')::double precision >= ?", *q.CreditsMin))
	}
	if q.CreditsMax != nil {
		baseBuilder = baseBuilder.Where(sq.Expr("(o.data->>'credits') IS NOT NULL AND (o.data->>'credits')::double precision <= ?", *q.CreditsMax))
	}

	var variantsBuilder sq.SelectBuilder
	if q.Kind == "course" {
		variantsBuilder = sq.Select("v.course_id AS id", "v.department_id", "v.category_id", "v.nature_id").
			From("catalog.projection_variants v").
			Join("base b ON b.id = v.course_id").
			Where(sq.Eq{"v.version": version})
		if q.TeacherID != "" {
			cSQL, cArgs, err := projectedCanonicalVersionExpr(version, q.TeacherID)
			if err != nil {
				return "", nil, err
			}
			variantsBuilder = variantsBuilder.Where(sq.Expr("v.teacher_ids @> ARRAY["+cSQL+"]::text[]", cArgs...))
		}
	} else {
		variantsBuilder = sq.Select("id", "department_id", "category_id", "nature_id").From("base")
	}

	eligibleBuilder := sq.Select("v.*").From("variants v")
	if len(q.DepartmentIDs) > 0 {
		lSQL, lArgs, err := projectedCanonicalListExpr(version, q.DepartmentIDs)
		if err != nil {
			return "", nil, err
		}
		eligibleBuilder = eligibleBuilder.Where(sq.Expr("v.department_id = ANY("+lSQL+")", lArgs...))
	} else if q.DepartmentID != "" {
		cSQL, cArgs, err := projectedCanonicalVersionExpr(version, q.DepartmentID)
		if err != nil {
			return "", nil, err
		}
		eligibleBuilder = eligibleBuilder.Where(sq.Expr("v.department_id = "+cSQL, cArgs...))
	}
	if q.NatureID != "" {
		cSQL, cArgs, err := projectedCanonicalVersionExpr(version, q.NatureID)
		if err != nil {
			return "", nil, err
		}
		eligibleBuilder = eligibleBuilder.Where(sq.Expr("v.nature_id = "+cSQL, cArgs...))
	}

	matchingBuilder := sq.Select("*").From("eligible")
	if len(q.CategoryIDs) > 0 {
		lSQL, lArgs, err := projectedCanonicalListExpr(version, q.CategoryIDs)
		if err != nil {
			return "", nil, err
		}
		matchingBuilder = matchingBuilder.Where(sq.Expr("category_id = ANY("+lSQL+")", lArgs...))
	} else if q.CategoryID != "" {
		cSQL, cArgs, err := projectedCanonicalVersionExpr(version, q.CategoryID)
		if err != nil {
			return "", nil, err
		}
		matchingBuilder = matchingBuilder.Where(sq.Expr("category_id = "+cSQL, cArgs...))
	}
	if q.CategoryID != "" || len(q.CategoryIDs) > 0 {
		optSub := sq.Select("id").From("catalog.projection_options").Where(sq.Eq{"version": version, "owner_kind": "course", "kind": "category"})
		matchingBuilder = matchingBuilder.Where(optSub.Prefix("category_id IN (").Suffix(")"))
	}

	var cteSQLs []string
	var cteArgs []any
	addCTE := func(name string, materialized bool, b sq.Sqlizer) error {
		s, a, err := b.ToSql()
		if err != nil {
			return err
		}
		mat := ""
		if materialized {
			mat = " MATERIALIZED"
		}
		cteSQLs = append(cteSQLs, name+" AS"+mat+" ("+s+")")
		cteArgs = append(cteArgs, a...)
		return nil
	}

	if err := addCTE("base", true, baseBuilder); err != nil {
		return "", nil, err
	}
	if err := addCTE("variants", false, variantsBuilder); err != nil {
		return "", nil, err
	}
	if err := addCTE("eligible", true, eligibleBuilder); err != nil {
		return "", nil, err
	}
	if err := addCTE("matching", true, matchingBuilder); err != nil {
		return "", nil, err
	}
	if err := addCTE("candidates", false,
		sq.Select(
			"m.id",
			"b.name",
			"COALESCE(array_agg(DISTINCT m.department_id) FILTER (WHERE m.department_id <> ''), '{}'::text[]) AS departments",
			"array_agg(DISTINCT m.category_id) AS categories",
			"array_agg(DISTINCT m.nature_id) AS natures",
		).From("matching m").Join("base b ON b.id = m.id").GroupBy("m.id", "b.name").OrderBy("m.id"),
	); err != nil {
		return "", nil, err
	}
	if err := addCTE("category_counts", false, sq.Select("category_id", "count(DISTINCT id) AS n", "array_agg(DISTINCT id) AS ids").From("eligible").GroupBy("category_id")); err != nil {
		return "", nil, err
	}
	if err := addCTE("department_counts", false, sq.Select("department_id", "count(DISTINCT id) AS n").From("matching").GroupBy("department_id")); err != nil {
		return "", nil, err
	}
	if err := addCTE("nature_counts", false, sq.Select("nature_id", "count(DISTINCT id) AS n").From("matching").GroupBy("nature_id")); err != nil {
		return "", nil, err
	}

	variantCountSQL, _, err := sq.Select("count(*)").From("eligible").ToSql()
	if err != nil {
		return "", nil, err
	}
	candidatesAggSQL, _, err := sq.Select("jsonb_agg(to_jsonb(c) ORDER BY id)").From("candidates c").ToSql()
	if err != nil {
		return "", nil, err
	}
	facetTotalSQL, _, err := sq.Select("count(DISTINCT id)").From("eligible").ToSql()
	if err != nil {
		return "", nil, err
	}
	catMembersSQL, _, err := sq.Select("jsonb_object_agg(category_id, ids)").From("category_counts").ToSql()
	if err != nil {
		return "", nil, err
	}
	catFacetsSQL, catFacetsArgs, err := sq.Select(`jsonb_agg(jsonb_build_object('id', o.id, 'name', o.name, 'count', COALESCE(cc.n, 0), 'review_count', 0) ORDER BY o.name COLLATE "C", o.id)`).
		From("catalog.projection_options o").
		LeftJoin("category_counts cc ON cc.category_id = o.id").
		Where(sq.Eq{"o.version": version, "o.owner_kind": q.Kind, "o.kind": "category"}).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	deptFacetsSQL, deptFacetsArgs, err := sq.Select(`jsonb_agg(jsonb_build_object('id', dc.department_id, 'name', o.name, 'count', dc.n, 'review_count', 0) ORDER BY o.department_sort_order NULLS LAST, o.name COLLATE "C", o.id)`).
		From("department_counts dc").
		Join("catalog.projection_objects o ON o.version = ? AND o.kind = 'department' AND o.id = dc.department_id", version).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	natureFacetsSQL, natureFacetsArgs, err := sq.Select(`jsonb_agg(jsonb_build_object('id', nc.nature_id, 'name', o.name, 'count', nc.n, 'review_count', 0) ORDER BY o.name COLLATE "C", nc.nature_id)`).
		From("nature_counts nc").
		Join("catalog.projection_objects o ON o.version = ? AND o.kind = 'nature' AND o.id = nc.nature_id", version).
		ToSql()
	if err != nil {
		return "", nil, err
	}

	outerArgs := append(append(catFacetsArgs, deptFacetsArgs...), natureFacetsArgs...)
	outerExpr := "jsonb_build_object(" +
		"'variant_count', (" + variantCountSQL + "), " +
		"'candidates', COALESCE((" + candidatesAggSQL + "), '[]'::jsonb), " +
		"'facet_total', (" + facetTotalSQL + "), " +
		"'category_members', COALESCE((" + catMembersSQL + "), '{}'::jsonb), " +
		"'category_facets', COALESCE((" + catFacetsSQL + "), '[]'::jsonb), " +
		"'department_facets', COALESCE((" + deptFacetsSQL + "), '[]'::jsonb), " +
		"'nature_facets', COALESCE((" + natureFacetsSQL + "), '[]'::jsonb))"

	return psql.Select().
		Column(sq.Expr(outerExpr, outerArgs...)).
		Prefix("WITH "+strings.Join(cteSQLs, ",\n"), cteArgs...).
		ToSql()
}
