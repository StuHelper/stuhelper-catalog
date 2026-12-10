package postgres

import (
	sq "github.com/Masterminds/squirrel"
	catalog "github.com/StuHelper/stuhelper-catalog"
)

// Build only predicates used by this page. A single optional-filter statement
// retains unrelated joins/subplans and can trigger expensive JIT compilation.
// Values remain bind parameters; column names below are module-owned constants.
func directoryPageQuery(f catalog.Filter, prefixLimit int, requireTeacherDirectory bool) (string, []any, error) {
	kindCond := "o.kind = 'teacher'"
	if f.Kind == "course" {
		kindCond = "o.kind = 'course'"
	}
	baseWhere := sq.And{
		sq.Expr(kindCond),
		notRedirectedExpr("o"),
	}
	if f.Kind == "teacher" && requireTeacherDirectory {
		baseWhere = append(baseWhere, markedTeacherExpr("o"))
	}
	if f.SchoolID != "" {
		baseWhere = append(baseWhere, sq.Eq{"o.school_id": f.SchoolID})
	}
	if f.After != "" {
		baseWhere = append(baseWhere, sq.Gt{"o.id": f.After})
	}
	if !f.IncludeInactive {
		baseWhere = append(baseWhere, sq.Expr("NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)"))
	}
	if f.IDs != nil {
		baseWhere = append(baseWhere, sq.Expr("o.id = ANY(?::text[])", f.IDs))
	}

	extraWhere := sq.And{}
	var searchExpr sq.Sqlizer
	if f.Query != "" {
		searchExpr = sq.Expr("catalog.matches_query(o.data->'object', ?)", f.Query)
		if prefixLimit == 0 {
			extraWhere = append(extraWhere,
				sq.Expr("catalog.search_tokens_v2(o.data->'object') @> catalog.search_tokens_v2(jsonb_build_object('name', ?::text))", f.Query),
				searchExpr,
			)
		}
	}

	fields := []struct{ column, value string }{
		{"department_id", f.DepartmentID},
		{"category_id", f.CategoryID},
		{"nature_id", f.NatureID},
	}
	if f.Kind == "course" && f.TeacherID != "" {
		var conditions []sq.Sqlizer
		for _, field := range fields {
			if field.value != "" {
				conditions = append(conditions, sq.Expr("COALESCE(NULLIF(taught."+field.column+", ''), NULLIF(taught.offering_"+field.column+", ''), course."+field.column+") = ?", field.value))
			}
		}
		tcPred, err := directoryTeacherCandidatesExpr(f.TeacherID, conditions)
		if err != nil {
			return "", nil, err
		}
		extraWhere = append(extraWhere, tcPred)
	} else if f.Kind == "course" {
		direct := sq.And{}
		tcKeys, err := colInRedirectArrayCol("tc.course_id", "o.id")
		if err != nil {
			return "", nil, err
		}
		related := sq.And{sq.Expr("tc.kind = 'term_course'"), tcKeys}
		for _, field := range fields {
			if field.value == "" {
				continue
			}
			if field.column != "nature_id" && prefixLimit == 0 {
				clsPred, err := directoryClassificationCandidatesExpr(field.column, field.value)
				if err != nil {
					return "", nil, err
				}
				extraWhere = append(extraWhere, clsPred)
			}
			direct = append(direct, sq.Eq{"o." + field.column: field.value})
			related = append(related, sq.Expr("COALESCE(NULLIF(cl."+field.column+", ''), NULLIF(tc."+field.column+", ''), o."+field.column+") = ?", field.value))
		}
		if len(direct) > 0 {
			tcSelfSQL, _, err := sq.Select("tc.id").Where(notExistsSubquery(sq.Select("1").From("catalog.redirects").Where("alias_id = tc.id"))).ToSql()
			if err != nil {
				return "", nil, err
			}
			tcAliasSQL, _, err := sq.Select("alias_id").From("catalog.redirects").Where("canonical_id = tc.id").ToSql()
			if err != nil {
				return "", nil, err
			}
			relSub := sq.Select("1").
				From("catalog.objects tc").
				LeftJoin("catalog.objects cl ON cl.kind = 'class' AND cl.term_course_id = ANY(ARRAY(" + tcSelfSQL + " UNION ALL " + tcAliasSQL + "))").
				Where(related)
			extraWhere = append(extraWhere, sq.Or{direct, existsSubquery(relSub)})
		}
	} else {
		if f.TeacherID != "" {
			extraWhere = append(extraWhere, sq.Eq{"o.id": f.TeacherID})
		}
		for _, field := range fields {
			if field.value != "" {
				extraWhere = append(extraWhere, sq.Expr("o."+field.column+" <> '' AND o."+field.column+" = ?", field.value))
			}
		}
	}

	if prefixLimit != 0 {
		filters := append(sq.And(nil), extraWhere...)
		if searchExpr != nil {
			filters = append(filters, searchExpr)
		}
		prefixSub := sq.Select("o.id", "o.name", "o.data", "o.department_id", "o.category_id", "o.nature_id").
			From("catalog.objects o").
			Where(baseWhere).
			OrderBy("o.id").
			Limit(uint64(prefixLimit))
		outer := psql.Select("(catalog.public_object(o.data->'object') || catalog.address_field(o.id))").
			FromSelect(prefixSub, "o").
			OrderBy("o.id").
			Limit(uint64(f.Limit + 1))
		if len(filters) > 0 {
			outer = outer.Where(filters)
		}
		return outer.ToSql()
	}

	outer := psql.Select("(catalog.public_object(o.data->'object') || catalog.address_field(o.id))").
		From("catalog.objects o").
		Where(baseWhere).
		OrderBy("o.id").
		Limit(uint64(f.Limit + 1))
	if len(extraWhere) > 0 {
		outer = outer.Where(extraWhere)
	}
	return outer.ToSql()
}

// Start from the selected teacher's assignments once. A correlated offering
// recheck can make the planner scan the whole course directory for a teacher
// with few matching courses. Materialization and an array InitPlan keep that
// work independent of the outer page while preserving the same class filters.
func directoryTeacherCandidatesExpr(teacherID string, conditions []sq.Sqlizer) (sq.Sqlizer, error) {
	teacherCond, err := colInRedirectArrayParam("a.teacher_id", teacherID)
	if err != nil {
		return nil, err
	}
	if len(conditions) == 0 {
		classesSQL, classesArgs, err := sq.Select("DISTINCT a.class_id").
			From("catalog.objects a").
			Where("a.kind = 'assignment'").
			Where(teacherCond).
			ToSql()
		if err != nil {
			return nil, err
		}
		offeringsSQL, _, err := sq.Select("DISTINCT cl.term_course_id").
			From("classes").
			Join("catalog.objects cl ON cl.id = classes.class_id AND cl.kind = 'class'").
			ToSql()
		if err != nil {
			return nil, err
		}
		finalSel := sq.Select("DISTINCT COALESCE(r.canonical_id, tc.course_id)").
			From("offerings").
			Join("catalog.objects tc ON tc.id = offerings.term_course_id AND tc.kind = 'term_course'").
			LeftJoin("catalog.redirects r ON r.alias_id = tc.course_id").
			Prefix("o.id = ANY(ARRAY(WITH classes AS MATERIALIZED ("+classesSQL+"), offerings AS MATERIALIZED ("+offeringsSQL+")", classesArgs...).
			Suffix("))")
		return finalSel, nil
	}

	taughtSQL, taughtArgs, err := sq.Select(
		"tc.course_id",
		"cl.department_id",
		"cl.category_id",
		"cl.nature_id",
		"tc.department_id AS offering_department_id",
		"tc.category_id AS offering_category_id",
		"tc.nature_id AS offering_nature_id",
	).From("catalog.objects a").
		Join("catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'").
		Join("catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'").
		Where("a.kind = 'assignment'").
		Where(teacherCond).
		ToSql()
	if err != nil {
		return nil, err
	}
	finalSel := sq.Select("DISTINCT course.id").
		From("taught").
		LeftJoin("catalog.redirects r ON r.alias_id = taught.course_id").
		Join("catalog.objects course ON course.id = COALESCE(r.canonical_id, taught.course_id) AND course.kind = 'course'").
		Prefix("o.id = ANY(ARRAY(WITH taught AS MATERIALIZED ("+taughtSQL+")", taughtArgs...).
		Suffix("))")
	for _, cond := range conditions {
		finalSel = finalSel.Where(cond)
	}
	return finalSel, nil
}

// A matching effective classification must occur on the course, offering or
// class. This indexable superset narrows candidates; the full predicate above
// still checks inheritance and all filters on the same offering/class.
func directoryClassificationCandidatesExpr(column, value string) (sq.Sqlizer, error) {
	return directoryClassificationPredicateExpr(column, "= ?", value)
}

func directoryClassificationCandidateListExpr(column string, values []string) (sq.Sqlizer, error) {
	return directoryClassificationPredicateExpr(column, "= ANY(?::text[])", values)
}

func directoryClassificationPredicateExpr(column, op string, val any) (sq.Sqlizer, error) {
	q1, a1, err := sq.Select("id").From("catalog.objects").Where("kind = 'course'").Where(column + " <> ''").Where(sq.Expr(column+" "+op, val)).ToSql()
	if err != nil {
		return nil, err
	}
	q2, a2, err := sq.Select("course_id").From("catalog.objects").Where("kind = 'term_course'").Where(column + " <> ''").Where(sq.Expr(column+" "+op, val)).ToSql()
	if err != nil {
		return nil, err
	}
	classKeysSQL, classKeysArgs, err := sq.Select(`DISTINCT COALESCE(r.canonical_id, cl.term_course_id) COLLATE "C" AS term_course_id`).
		From("catalog.objects cl").
		LeftJoin("catalog.redirects r ON r.alias_id = cl.term_course_id").
		Where("cl.kind = 'class'").
		Where("cl." + column + " <> ''").
		Where(sq.Expr("cl."+column+" "+op, val)).
		ToSql()
	if err != nil {
		return nil, err
	}
	broadSQL, _, err := sq.Select().Column(existsSubquery(sq.Select("1").From("class_keys").Offset(512))).Suffix("AS value").ToSql()
	if err != nil {
		return nil, err
	}
	broadValSQL, _, err := sq.Select("value").From("broad").ToSql()
	if err != nil {
		return nil, err
	}
	narrowBranchSQL, _, err := sq.Select("tc.course_id").
		From("class_keys").
		Join(`catalog.objects tc ON tc.id = class_keys.term_course_id COLLATE "default" AND tc.kind = 'term_course'`).
		Where("NOT (" + broadValSQL + ")").
		ToSql()
	if err != nil {
		return nil, err
	}
	tcScanSub := sq.Select("id", "course_id").From("catalog.objects").Where("kind = 'term_course'").Offset(0)
	broadBranchSQL, _, err := sq.Select("tc.course_id").
		FromSelect(tcScanSub, "tc").
		Join(`class_keys ON class_keys.term_course_id = tc.id COLLATE "C"`).
		Where("(" + broadValSQL + ")").
		ToSql()
	if err != nil {
		return nil, err
	}
	q3SQL, _, err := sq.Select("course_id").
		From("(" + "WITH class_keys AS MATERIALIZED (" + classKeysSQL + "), broad AS MATERIALIZED (" + broadSQL + ") " + narrowBranchSQL + " UNION ALL " + broadBranchSQL + ") classified_courses").
		ToSql()
	if err != nil {
		return nil, err
	}
	allArgs := append(append(a1, a2...), classKeysArgs...)
	outer := sq.Select(`DISTINCT COALESCE(cr.canonical_id, candidate.id) COLLATE "C"`).
		From("(" + q1 + " UNION ALL " + q2 + " UNION ALL " + q3SQL + ") candidate").
		LeftJoin("catalog.redirects cr ON cr.alias_id = candidate.id").
		Prefix("o.id = ANY((ARRAY(").
		Suffix(`)) COLLATE "default")`)
	outerSQL, _, err := outer.ToSql()
	if err != nil {
		return nil, err
	}
	return sq.Expr(outerSQL, allArgs...), nil
}
