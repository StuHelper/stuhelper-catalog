package postgres

import (
	sq "github.com/Masterminds/squirrel"
	catalog "github.com/StuHelper/stuhelper-catalog"
)

var psql = sq.StatementBuilder.PlaceholderFormat(sq.Dollar)

func officialTeacherCond(directory, object string) string {
	return directory + `.official AND (` + directory + `.homepage_manual OR (` +
		directory + `.matched_name=` + object + `.name AND ` + directory + `.matched_department_id=` + object + `.department_id))`
}

func homepageTeacherEvidenceCond(directory, object string) string {
	return directory + `.verified_homepage OR (` + officialTeacherCond(directory, object) + `)`
}

func existsSubquery(b sq.SelectBuilder) sq.Sqlizer {
	return b.Prefix("EXISTS(").Suffix(")")
}

func notExistsSubquery(b sq.SelectBuilder) sq.Sqlizer {
	return b.Prefix("NOT EXISTS(").Suffix(")")
}

func markedTeacherExpr(alias string) sq.Sqlizer {
	return existsSubquery(
		sq.Select("1").
			From("catalog.teacher_directory td").
			Where("td.teacher_id = " + alias + ".id").
			Where("td.school_id = " + alias + ".school_id").
			Where("(td.teaching OR " + homepageTeacherEvidenceCond("td", alias) + ")"),
	)
}

func teacherVisibilityExpr(alias string, require bool) sq.Sqlizer {
	if !require {
		return nil
	}
	return sq.Or{
		sq.Expr(alias + ".kind <> 'teacher'"),
		markedTeacherExpr(alias),
	}
}

func notRedirectedExpr(alias string) sq.Sqlizer {
	return notExistsSubquery(
		sq.Select("1").From("catalog.redirects r").Where("r.alias_id = " + alias + ".id"),
	)
}

func redirectUnionSQL(expr string, unionAll bool, args ...any) (string, []any, error) {
	first := sq.Select().Column(sq.Expr(expr, args...))
	second := sq.Select("alias_id").From("catalog.redirects").Where(sq.Expr("canonical_id = "+expr, args...))
	s1, a1, err := first.ToSql()
	if err != nil {
		return "", nil, err
	}
	s2, a2, err := second.ToSql()
	if err != nil {
		return "", nil, err
	}
	op := " UNION "
	if unionAll {
		op = " UNION ALL "
	}
	return s1 + op + s2, append(a1, a2...), nil
}

func colInRedirectUnion(col, targetExpr string, unionAll bool, args ...any) (sq.Sqlizer, error) {
	uSQL, uArgs, err := redirectUnionSQL(targetExpr, unionAll, args...)
	if err != nil {
		return nil, err
	}
	return sq.Expr(col+" IN ("+uSQL+")", uArgs...), nil
}

func colInRedirectParam(col, value string) (sq.Sqlizer, error) {
	return colInRedirectUnion(col, "?::text", false, value)
}

func colInRedirectArrayParam(col, value string) (sq.Sqlizer, error) {
	uSQL, uArgs, err := redirectUnionSQL("?::text", true, value)
	if err != nil {
		return nil, err
	}
	return sq.Expr(col+" = ANY(ARRAY("+uSQL+"))", uArgs...), nil
}

func colInRedirectArrayCol(col, targetCol string) (sq.Sqlizer, error) {
	uSQL, uArgs, err := redirectUnionSQL(targetCol+"::text", true)
	if err != nil {
		return nil, err
	}
	return sq.Expr(col+" = ANY(ARRAY("+uSQL+"))", uArgs...), nil
}

// Restrict a relation page from the selected end of the relation first. The
// complete predicates in List still enforce classification and same-term
// semantics. Resolving only matching keys avoids a correlated scan of every
// offering for a teacher with few or no assignments.
func applyDirectoryCandidates(sb sq.SelectBuilder, f catalog.Filter) (sq.SelectBuilder, error) {
	if f.Kind == "term_course" && f.CourseID != "" {
		cond, err := colInRedirectParam("o.course_id", f.CourseID)
		if err != nil {
			return sb, err
		}
		sb = sb.Where(cond)
	}
	if f.Kind == "term_course" && f.TeacherID != "" {
		teacherCond, err := colInRedirectParam("a.teacher_id", f.TeacherID)
		if err != nil {
			return sb, err
		}
		sub := sq.Select("catalog.canonical(cl.term_course_id)").
			From("catalog.objects a").
			Join("catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'").
			Where("a.kind = 'assignment'").
			Where(teacherCond)
		sb = sb.Where(sub.Prefix("o.id IN (").Suffix(")"))
	}
	if f.Kind == "course" && f.TeacherID != "" {
		teacherCond, err := colInRedirectParam("a.teacher_id", f.TeacherID)
		if err != nil {
			return sb, err
		}
		sub := sq.Select("catalog.canonical(tc.course_id)").
			From("catalog.objects a").
			Join("catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'").
			Join("catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'").
			Where("a.kind = 'assignment'").
			Where(teacherCond)
		sb = sb.Where(sub.Prefix("o.id IN (").Suffix(")"))
	}
	if f.Kind == "teacher" && (f.CourseID != "" || f.ClassID != "" || f.TermCourseID != "") {
		sub := sq.Select("catalog.canonical(a.teacher_id)").
			From("catalog.objects a").
			Join("catalog.objects cl ON cl.id = a.class_id AND cl.kind = 'class'").
			Join("catalog.objects tc ON tc.id = cl.term_course_id AND tc.kind = 'term_course'").
			Where("a.kind = 'assignment'")
		if f.CourseID != "" {
			courseCond, err := colInRedirectParam("tc.course_id", f.CourseID)
			if err != nil {
				return sb, err
			}
			sub = sub.Where(courseCond)
		}
		if f.TermCourseID != "" {
			tcCond, err := colInRedirectParam("cl.term_course_id", f.TermCourseID)
			if err != nil {
				return sb, err
			}
			sub = sub.Where(tcCond)
		}
		if f.ClassID != "" {
			sub = sub.Where(sq.Eq{"a.class_id": f.ClassID})
		}
		sb = sb.Where(sub.Prefix("o.id IN (").Suffix(")"))
	}
	return sb, nil
}
