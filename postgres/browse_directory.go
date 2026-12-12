package postgres

import (
	"strings"

	sq "github.com/Masterminds/squirrel"
	c "github.com/StuHelper/stuhelper-catalog"
)

func directorySelectionQuery(q c.DirectoryQuery) (string, []any, error) {
	kindCond := "o.kind = 'course'"
	if q.Kind == "teacher" {
		kindCond = "o.kind = 'teacher'"
	}
	baseBuilder := sq.Select("o.id", "o.name", "o.department_id", "o.category_id", "o.nature_id").
		From("catalog.objects o").
		Where(sq.Eq{"o.school_id": q.SchoolID}).
		Where(kindCond).
		Where("NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)").
		Where(notRedirectedExpr("o"))
	if q.Kind == "teacher" {
		baseBuilder = baseBuilder.Where(markedTeacherExpr("o"))
	}
	if q.Query != "" {
		baseBuilder = baseBuilder.
			Where(sq.Expr("catalog.search_tokens_v2(o.data->'object') @> catalog.search_tokens_v2(jsonb_build_object('name', ?::text))", q.Query)).
			Where(sq.Expr("catalog.matches_query(o.data->'object', ?)", q.Query))
	}
	if q.CreditsMin != nil {
		baseBuilder = baseBuilder.Where(sq.Expr("(o.data->'object'->>'credits') IS NOT NULL AND (o.data->'object'->>'credits')::double precision >= ?", *q.CreditsMin))
	}
	if q.CreditsMax != nil {
		baseBuilder = baseBuilder.Where(sq.Expr("(o.data->'object'->>'credits') IS NOT NULL AND (o.data->'object'->>'credits')::double precision <= ?", *q.CreditsMax))
	}

	eligibleBuilder := sq.Select("v.id", "v.department_id", "v.category_id", "v.nature_id").
		From("variants v").
		Limit(500001)
	if len(q.DepartmentIDs) > 0 {
		eligibleBuilder = eligibleBuilder.Where(sq.Expr("v.department_id = ANY(?::text[])", q.DepartmentIDs))
		if q.Kind == "course" && q.TeacherID == "" {
			pred, err := directoryClassificationCandidateListExpr("department_id", q.DepartmentIDs)
			if err != nil {
				return "", nil, err
			}
			baseBuilder = baseBuilder.Where(pred)
		} else if q.Kind == "teacher" {
			baseBuilder = baseBuilder.Where(sq.Expr("o.department_id = ANY(?::text[])", q.DepartmentIDs))
		}
	} else if q.DepartmentID != "" {
		eligibleBuilder = eligibleBuilder.Where(sq.Eq{"v.department_id": q.DepartmentID})
		if q.Kind == "course" && q.TeacherID == "" {
			pred, err := directoryClassificationCandidatesExpr("department_id", q.DepartmentID)
			if err != nil {
				return "", nil, err
			}
			baseBuilder = baseBuilder.Where(pred)
		} else if q.Kind == "teacher" {
			baseBuilder = baseBuilder.Where(sq.Eq{"o.department_id": q.DepartmentID})
		}
	}
	if q.NatureID != "" {
		eligibleBuilder = eligibleBuilder.Where(sq.Eq{"v.nature_id": q.NatureID})
		if q.Kind == "course" && q.TeacherID == "" {
			pred, err := directoryClassificationCandidatesExpr("nature_id", q.NatureID)
			if err != nil {
				return "", nil, err
			}
			baseBuilder = baseBuilder.Where(pred)
		} else if q.Kind == "teacher" {
			baseBuilder = baseBuilder.Where(sq.Eq{"o.nature_id": q.NatureID})
		}
	}

	matchingBuilder := sq.Select("*").From("eligible")
	if len(q.CategoryIDs) > 0 {
		matchingBuilder = matchingBuilder.Where(sq.Expr("category_id = ANY(?::text[])", q.CategoryIDs))
	} else if q.CategoryID != "" {
		matchingBuilder = matchingBuilder.Where(sq.Eq{"category_id": q.CategoryID})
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

	if q.Kind == "course" {
		ck1SQL, _, err := sq.Select("id", "id AS source_id").From("base").ToSql()
		if err != nil {
			return "", nil, err
		}
		ck2SQL, _, err := sq.Select("b.id", "r.alias_id").From("base b").Join("catalog.redirects r ON r.canonical_id = b.id").ToSql()
		if err != nil {
			return "", nil, err
		}
		cteSQLs = append(cteSQLs, "course_keys AS ("+ck1SQL+" UNION ALL "+ck2SQL+")")

		if err := addCTE("offerings", false,
			sq.Select("ck.id AS course_id", "tc.id", "tc.department_id", "tc.category_id", "tc.nature_id").
				From("catalog.objects tc").
				Join("course_keys ck ON ck.source_id = tc.course_id").
				Where(sq.Eq{"tc.school_id": q.SchoolID, "tc.kind": "term_course"}).
				Where("NOT COALESCE((tc.data->'object'->>'inactive')::boolean, false)"),
		); err != nil {
			return "", nil, err
		}
		if err := addCTE("classes", false,
			sq.Select("cl.id", "COALESCE(r.canonical_id, cl.term_course_id) AS term_course_id", "cl.department_id", "cl.category_id", "cl.nature_id").
				From("catalog.objects cl").
				LeftJoin("catalog.redirects r ON r.alias_id = cl.term_course_id").
				Where(sq.Eq{"cl.school_id": q.SchoolID, "cl.kind": "class"}).
				Where("NOT COALESCE((cl.data->'object'->>'inactive')::boolean, false)"),
		); err != nil {
			return "", nil, err
		}

		v2 := sq.Select(
			"b.id",
			"COALESCE(NULLIF(cl.department_id, ''), NULLIF(tc.department_id, ''), b.department_id) AS department_id",
			"COALESCE(NULLIF(cl.category_id, ''), NULLIF(tc.category_id, ''), b.category_id) AS category_id",
			"COALESCE(NULLIF(cl.nature_id, ''), NULLIF(tc.nature_id, ''), b.nature_id) AS nature_id",
		).From("base b").
			Join("offerings tc ON tc.course_id = b.id").
			LeftJoin("classes cl ON cl.term_course_id = tc.id")

		if q.TeacherID != "" {
			aTeacher, err := colInRedirectUnion("a.teacher_id", "?::text", true, q.TeacherID)
			if err != nil {
				return "", nil, err
			}
			aClass, err := colInRedirectUnion("a.class_id", "cl.id", true)
			if err != nil {
				return "", nil, err
			}
			v2 = v2.Where(existsSubquery(
				sq.Select("1").From("catalog.objects a").
					Where("a.kind = 'assignment'").
					Where(sq.Eq{"a.school_id": q.SchoolID}).
					Where(aTeacher).
					Where(aClass).
					Where("NOT COALESCE((a.data->'object'->>'inactive')::boolean, false)"),
			))
			if err := addCTE("variants", false, v2); err != nil {
				return "", nil, err
			}
		} else {
			v1SQL, _, err := sq.Select("id", "department_id", "category_id", "nature_id").From("base").ToSql()
			if err != nil {
				return "", nil, err
			}
			v2SQL, v2Args, err := v2.ToSql()
			if err != nil {
				return "", nil, err
			}
			cteSQLs = append(cteSQLs, "variants AS ("+v1SQL+" UNION ALL "+v2SQL+")")
			cteArgs = append(cteArgs, v2Args...)
		}
	} else {
		if err := addCTE("variants", false, sq.Select("id", "department_id", "category_id", "nature_id").From("base")); err != nil {
			return "", nil, err
		}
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
		).From("matching m").Join("base b ON b.id = m.id").GroupBy("m.id", "b.name").OrderBy("m.id").Limit(100001),
	); err != nil {
		return "", nil, err
	}

	hasCategoryFilter := q.CategoryID != "" || len(q.CategoryIDs) > 0
	if hasCategoryFilter {
		if err := addCTE("category_counts", true, sq.Select("category_id", "count(DISTINCT id) AS n", "array_agg(DISTINCT id) AS ids").From("eligible").GroupBy("category_id")); err != nil {
			return "", nil, err
		}
	} else {
		if err := addCTE("category_counts", false, sq.Select("category_id", "count(DISTINCT id) AS n").From("eligible").GroupBy("category_id")); err != nil {
			return "", nil, err
		}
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
	candidatesAggSQL, _, err := sq.Select("jsonb_agg(to_jsonb(v) ORDER BY id)").From("candidates v").ToSql()
	if err != nil {
		return "", nil, err
	}
	facetTotalSQL, _, err := sq.Select("count(DISTINCT id)").From("eligible").ToSql()
	if err != nil {
		return "", nil, err
	}
	categoryMembersExpr := "'{}'::jsonb"
	if hasCategoryFilter {
		cmSQL, _, err := sq.Select("jsonb_object_agg(category_id, ids)").From("category_counts").ToSql()
		if err != nil {
			return "", nil, err
		}
		categoryMembersExpr = "COALESCE((" + cmSQL + "), '{}'::jsonb)"
	}

	catFacetsBuilder := sq.Select(`jsonb_agg(jsonb_build_object('id', ca.id, 'name', ca.name, 'count', COALESCE(cc.n, 0), 'review_count', 0) ORDER BY ca.name COLLATE "C", ca.id)`).
		From("catalog.objects ca").
		LeftJoin("category_counts cc ON cc.category_id = ca.id").
		Where("ca.kind = 'category'").
		Where(sq.Eq{"ca.school_id": q.SchoolID}).
		Where("NOT COALESCE((ca.data->'object'->>'inactive')::boolean, false)").
		Where(notRedirectedExpr("ca"))
	if q.Kind == "teacher" {
		catFacetsBuilder = catFacetsBuilder.Where("FALSE")
	}
	catFacetsSQL, catFacetsArgs, err := catFacetsBuilder.ToSql()
	if err != nil {
		return "", nil, err
	}
	deptFacetsSQL, deptFacetsArgs, err := sq.Select(`jsonb_agg(jsonb_build_object('id', dc.department_id, 'name', d.name, 'count', dc.n, 'review_count', 0) ORDER BY d.department_sort_key)`).
		From("department_counts dc").
		Join("catalog.objects d ON d.id = dc.department_id AND d.kind = 'department' AND d.school_id = ? AND NOT COALESCE((d.data->'object'->>'inactive')::boolean, false)", q.SchoolID).
		Where(notRedirectedExpr("d")).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	natureFacetsSQL, natureFacetsArgs, err := sq.Select(`jsonb_agg(jsonb_build_object('id', n.id, 'name', n.name, 'count', nc.n, 'review_count', 0) ORDER BY n.name COLLATE "C", n.id)`).
		From("nature_counts nc").
		Join("catalog.objects n ON n.id = nc.nature_id AND n.kind = 'nature' AND n.school_id = ?", q.SchoolID).
		Where("NOT COALESCE((n.data->'object'->>'inactive')::boolean, false)").
		Where(notRedirectedExpr("n")).
		ToSql()
	if err != nil {
		return "", nil, err
	}

	outerArgs := append(append(catFacetsArgs, deptFacetsArgs...), natureFacetsArgs...)
	outerExpr := "jsonb_build_object(" +
		"'variant_count', (" + variantCountSQL + "), " +
		"'candidates', COALESCE((" + candidatesAggSQL + "), '[]'::jsonb), " +
		"'facet_total', (" + facetTotalSQL + "), " +
		"'category_members', " + categoryMembersExpr + ", " +
		"'category_facets', COALESCE((" + catFacetsSQL + "), '[]'::jsonb), " +
		"'department_facets', COALESCE((" + deptFacetsSQL + "), '[]'::jsonb), " +
		"'nature_facets', COALESCE((" + natureFacetsSQL + "), '[]'::jsonb))"

	return psql.Select().
		Column(sq.Expr(outerExpr, outerArgs...)).
		Prefix("WITH "+strings.Join(cteSQLs, ",\n"), cteArgs...).
		ToSql()
}
