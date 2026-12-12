package postgres

import (
	sq "github.com/Masterminds/squirrel"
	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/jackc/pgx/v5"
)

func (t *transaction) queryObjects(query string, args ...any) ([]catalog.Object, error) {
	rows, err := t.tx.Query(t.ctx, query, args...)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := []catalog.Object{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, safe(err)
		}
		v, err := decodeOne[catalog.Object](raw, nil)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, safe(rows.Err())
}

// Filters follow the same offering and teaching class; independent EXISTS clauses
// must not combine one term's category with another term's teacher.
func (t *transaction) List(f catalog.Filter) ([]catalog.Object, error) {
	if t.projectionRead && f.Kind != "school" {
		return t.projectedList(f)
	}
	if (f.Kind == "course" || f.Kind == "teacher") && f.CourseID == "" && f.TermID == "" && f.TermCourseID == "" && f.ClassID == "" {
		// These bounded pages are latency-sensitive. LLVM compilation of the
		// relational predicates can exceed the query's work and memory budget.
		// The setting ends with this transaction; other module queries keep theirs.
		if err := t.q.SetLocalJitOff(t.ctx); err != nil {
			return nil, safe(err)
		}
		prefixLimit := 0
		if f.Query != "" && f.DepartmentID == "" && f.CategoryID == "" && f.NatureID == "" && f.TeacherID == "" && f.IDs == nil {
			prefixLimit = 128
		} else if f.Kind == "course" && f.CategoryID != "" && f.Query == "" && f.DepartmentID == "" && f.NatureID == "" && f.TeacherID == "" && f.IDs == nil {
			// Only broad categories benefit from scanning an ordered course prefix.
			// Stop this covering-index probe after 4097 matching class keys.
			broad, err := t.q.IsBroadCourseCategory(t.ctx, db.IsBroadCourseCategoryParams{
				CategoryID: f.CategoryID,
				Column2:    f.SchoolID,
			})
			if err != nil {
				return nil, safe(err)
			}
			if broad {
				prefixLimit = 512
			}
		}
		if prefixLimit != 0 {
			q, args, err := directoryPageQuery(f, prefixLimit, t.requireTeacherDirectory)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			rows, err := t.queryObjects(q, append([]any{pgx.QueryExecModeExec}, args...)...)
			if err != nil {
				return nil, err
			}
			if len(rows) >= f.Limit+1 {
				return rows, nil
			}
		}
		q, args, err := directoryPageQuery(f, 0, t.requireTeacherDirectory)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		// Selectivity differs substantially across departments and categories.
		// Keep bind parameters, but plan each page for its actual values.
		return t.queryObjects(q, append([]any{pgx.QueryExecModeExec}, args...)...)
	}

	firstTermKey := catalog.FirstTermOrderKeyFor(t.ctx)
	sb := psql.Select("(catalog.public_object(o.data->'object') || catalog.address_field(o.id)) || CASE WHEN o.kind = 'term' THEN jsonb_build_object('term_order_key', COALESCE(tr.sort_key, 0)) ELSE '{}'::jsonb END").
		From("catalog.objects o").
		LeftJoin("catalog.term_orders tr ON tr.id = o.id AND tr.school_id = o.school_id").
		LeftJoin("catalog.objects parent_class ON parent_class.id = o.class_id AND parent_class.kind = 'class'").
		LeftJoin("catalog.redirects parent_redirect ON parent_redirect.alias_id = COALESCE(NULLIF(o.term_course_id, ''), parent_class.term_course_id)").
		LeftJoin("catalog.objects parent_offering ON parent_offering.id = COALESCE(parent_redirect.canonical_id, NULLIF(o.term_course_id, ''), parent_class.term_course_id) AND parent_offering.kind = 'term_course'").
		Where(sq.Eq{"o.kind": f.Kind}).
		Where(notRedirectedExpr("o"))

	if !f.IncludeInactive {
		sb = sb.Where("NOT COALESCE((o.data->'object'->>'inactive')::boolean, false)")
	}
	if f.SchoolID != "" {
		sb = sb.Where(sq.Eq{"o.school_id": f.SchoolID})
	}
	order := "o.id"
	switch f.Kind {
	case "term":
		order = "COALESCE(tr.sort_key, 0) DESC, o.id"
		sb = sb.Where(sq.GtOrEq{"tr.sort_key": firstTermKey})
		if f.After != "" {
			prevSortSub := sq.Select("sort_key").From("catalog.term_orders").Where(sq.Expr("id = catalog.canonical(?::text) AND school_id = o.school_id", f.After))
			prevSQL, prevArgs, err := prevSortSub.ToSql()
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			sb = sb.Where(sq.Expr("(-COALESCE(tr.sort_key, 0), o.id) > (-COALESCE(("+prevSQL+"), 0), ?::text)", append(prevArgs, f.After)...))
		}
	case "department":
		order = "o.department_sort_key"
		if f.After != "" {
			prevDeptSub := sq.Select("prev.department_sort_key").From("catalog.objects prev").Where(sq.Eq{"prev.id": f.After, "prev.kind": "department"})
			sb = sb.Where(prevDeptSub.Prefix("o.department_sort_key > (").Suffix(")"))
		}
	default:
		if f.After != "" {
			sb = sb.Where(sq.Gt{"o.id": f.After})
		}
	}
	if f.IDs != nil {
		sb = sb.Where(sq.Expr("o.id = ANY(?::text[])", f.IDs))
	}
	if f.Query != "" {
		if f.Kind == "school" {
			sb = sb.Where(sq.Expr(`CASE WHEN ?::text ~ '^[0-9]+$' THEN o.id = ?::text OR o.data->'object'->>'code' = ?::text OR (length(?::text) = 5 AND ((o.id ~ '^[0-9]{10}$' AND right(o.id, 5) = ?::text) OR (o.data->'object'->>'code' ~ '^[0-9]{10}$' AND right(o.data->'object'->>'code', 5) = ?::text))) ELSE catalog.matches_query(o.data->'object', ?::text) END`, f.Query, f.Query, f.Query, f.Query, f.Query, f.Query, f.Query))
		} else {
			sb = sb.Where(sq.Expr("catalog.matches_query(o.data->'object', ?)", f.Query))
		}
	}

	if f.CourseID != "" {
		c1, err := colInRedirectParam("o.course_id", f.CourseID)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		c2, err := colInRedirectParam("parent_offering.course_id", f.CourseID)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		courseOr := sq.Or{
			c1,
			sq.And{sq.Eq{"o.kind": "course"}, sq.Eq{"o.id": f.CourseID}},
			c2,
		}
		if f.Kind == "term" {
			tcCourseCond, err := colInRedirectParam("tc.course_id", f.CourseID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			courseOr = append(courseOr, existsSubquery(
				sq.Select("1").From("catalog.objects tc").
					Where("tc.kind = 'term_course'").
					Where("tc.school_id = o.school_id").
					Where("catalog.canonical(tc.term_id) = o.id").
					Where(tcCourseCond).
					Where("NOT COALESCE((tc.data->'object'->>'inactive')::boolean, false)"),
			))
		}
		if f.Kind == "teacher" {
			teacherRedirect, err := colInRedirectUnion("a.teacher_id", "o.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			tcCourseCond, err := colInRedirectParam("tc.course_id", f.CourseID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			teacherCourseSub := sq.Select("1").
				From("catalog.objects a").
				Join("catalog.objects cl ON cl.id = a.class_id").
				Join("catalog.objects tc ON tc.id = cl.term_course_id").
				Join("catalog.term_orders offered ON offered.id = catalog.canonical(tc.term_id) AND offered.school_id = tc.school_id").
				Where(sq.GtOrEq{"offered.sort_key": firstTermKey}).
				Where("NOT COALESCE((tc.data->'object'->>'inactive')::boolean, false)").
				Where("NOT COALESCE((cl.data->'object'->>'inactive')::boolean, false)").
				Where("NOT COALESCE((a.data->'object'->>'inactive')::boolean, false)").
				Where("a.kind = 'assignment'").
				Where(teacherRedirect).
				Where(tcCourseCond)
			if f.TermID != "" {
				teacherCourseSub = teacherCourseSub.Where(sq.Expr("catalog.canonical(tc.term_id) = catalog.canonical(?::text)", f.TermID))
			}
			courseOr = append(courseOr, existsSubquery(teacherCourseSub))
		}
		sb = sb.Where(courseOr)
	}

	if f.Kind == "course" {
		tcSelfSQL, _, err := sq.Select("tc.id::text").Where(notExistsSubquery(sq.Select("1").From("catalog.redirects").Where("alias_id = tc.id"))).ToSql()
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		tcAliasSQL, _, err := sq.Select("alias_id").From("catalog.redirects").Where("canonical_id = tc.id").ToSql()
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		tcCourseRedirect, err := colInRedirectUnion("tc.course_id", "o.id::text", false)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		courseRelSub := sq.Select("1").
			From("catalog.objects tc").
			LeftJoin("catalog.objects cl ON cl.term_course_id IN (" + tcSelfSQL + " UNION " + tcAliasSQL + ") AND cl.kind = 'class'").
			Where("tc.kind = 'term_course'").
			Where(tcCourseRedirect)
		if f.TermID != "" {
			courseRelSub = courseRelSub.Where(sq.Eq{"tc.term_id": f.TermID})
		}
		if f.DepartmentID != "" {
			courseRelSub = courseRelSub.Where(sq.Expr("COALESCE(NULLIF(cl.department_id, ''), NULLIF(tc.department_id, ''), o.department_id) = ?", f.DepartmentID))
		}
		if f.CategoryID != "" {
			courseRelSub = courseRelSub.Where(sq.Expr("COALESCE(NULLIF(cl.category_id, ''), NULLIF(tc.category_id, ''), o.category_id) = ?", f.CategoryID))
		}
		if f.NatureID != "" {
			courseRelSub = courseRelSub.Where(sq.Expr("COALESCE(NULLIF(cl.nature_id, ''), NULLIF(tc.nature_id, ''), o.nature_id) = ?", f.NatureID))
		}
		if f.TeacherID != "" {
			clRedirect, err := colInRedirectUnion("a.class_id", "cl.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			tRedirect, err := colInRedirectParam("a.teacher_id", f.TeacherID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			courseRelSub = courseRelSub.Where(existsSubquery(
				sq.Select("1").From("catalog.objects a").Where("a.kind = 'assignment'").Where(clRedirect).Where(tRedirect),
			))
		}
		courseCond := sq.Or{existsSubquery(courseRelSub)}
		if f.TermID == "" && f.TeacherID == "" {
			direct := sq.And{sq.Expr("TRUE")}
			if f.DepartmentID != "" {
				direct = append(direct, sq.Eq{"o.department_id": f.DepartmentID})
			}
			if f.CategoryID != "" {
				direct = append(direct, sq.Eq{"o.category_id": f.CategoryID})
			}
			if f.NatureID != "" {
				direct = append(direct, sq.Eq{"o.nature_id": f.NatureID})
			}
			courseCond = append(courseCond, direct)
		}
		sb = sb.Where(courseCond)
	} else {
		if f.DepartmentID != "" {
			sb = sb.Where(sq.Eq{"o.department_id": f.DepartmentID})
		}
		if f.CategoryID != "" {
			sb = sb.Where(sq.Eq{"o.category_id": f.CategoryID})
		}
		if f.NatureID != "" {
			sb = sb.Where(sq.Eq{"o.nature_id": f.NatureID})
		}
		if f.TermID != "" {
			termOr := sq.Or{
				sq.Eq{"o.term_id": f.TermID},
				sq.And{sq.Eq{"o.kind": "term"}, sq.Eq{"o.id": f.TermID}},
				sq.Eq{"parent_offering.term_id": f.TermID},
			}
			if f.Kind == "teacher" {
				teacherRedirect, err := colInRedirectUnion("a.teacher_id", "o.id::text", false)
				if err != nil {
					return nil, catalog.ErrUnavailable
				}
				teacherTermSub := sq.Select("1").
					From("catalog.objects a").
					Join("catalog.objects cl ON cl.id = a.class_id").
					Join("catalog.objects tc ON tc.id = cl.term_course_id").
					Join("catalog.term_orders offered ON offered.id = catalog.canonical(tc.term_id) AND offered.school_id = tc.school_id").
					Where(sq.GtOrEq{"offered.sort_key": firstTermKey}).
					Where("NOT COALESCE((tc.data->'object'->>'inactive')::boolean, false)").
					Where("NOT COALESCE((cl.data->'object'->>'inactive')::boolean, false)").
					Where("NOT COALESCE((a.data->'object'->>'inactive')::boolean, false)").
					Where("a.kind = 'assignment'").
					Where(teacherRedirect).
					Where(sq.Expr("catalog.canonical(tc.term_id) = catalog.canonical(?::text)", f.TermID))
				if f.CourseID != "" {
					tcCourseCond, err := colInRedirectParam("tc.course_id", f.CourseID)
					if err != nil {
						return nil, catalog.ErrUnavailable
					}
					teacherTermSub = teacherTermSub.Where(tcCourseCond)
				}
				termOr = append(termOr, existsSubquery(teacherTermSub))
			}
			sb = sb.Where(termOr)
		}
		if f.TeacherID != "" {
			tRedirect, err := colInRedirectParam("o.teacher_id", f.TeacherID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			aTeacherRedirect, err := colInRedirectParam("a.teacher_id", f.TeacherID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			classIDRedirect, err := colInRedirectUnion("a.class_id", "o.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			schedClassRedirect, err := colInRedirectUnion("a.class_id", "o.class_id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			tcIDRedirect, err := colInRedirectUnion("cl.term_course_id", "o.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			assignSub := sq.Select("1").
				From("catalog.objects a").
				Join("catalog.objects cl ON cl.id = a.class_id").
				Where("a.kind = 'assignment'").
				Where(aTeacherRedirect).
				Where(sq.Or{
					sq.And{sq.Eq{"o.kind": "class"}, classIDRedirect},
					sq.And{sq.Eq{"o.kind": "schedule"}, schedClassRedirect},
					sq.And{sq.Eq{"o.kind": "term_course"}, tcIDRedirect},
				})
			sb = sb.Where(sq.Or{
				tRedirect,
				sq.And{sq.Eq{"o.kind": "teacher"}, sq.Eq{"o.id": f.TeacherID}},
				existsSubquery(assignSub),
			})
		}
	}

	if f.TermCourseID != "" {
		tc1, err := colInRedirectParam("o.term_course_id", f.TermCourseID)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		tc2, err := colInRedirectParam("parent_class.term_course_id", f.TermCourseID)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		tcOr := sq.Or{tc1, sq.Eq{"o.id": f.TermCourseID}, tc2}
		if f.Kind == "teacher" {
			aTeacherRedirect, err := colInRedirectUnion("a.teacher_id", "o.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			clTCRedirect, err := colInRedirectParam("cl.term_course_id", f.TermCourseID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			tcOr = append(tcOr, existsSubquery(
				sq.Select("1").From("catalog.objects a").
					Join("catalog.objects cl ON cl.id = a.class_id").
					Where("a.kind = 'assignment'").
					Where(aTeacherRedirect).
					Where(clTCRedirect),
			))
		}
		sb = sb.Where(tcOr)
	}

	if f.ClassID != "" {
		cl1, err := colInRedirectParam("o.class_id", f.ClassID)
		if err != nil {
			return nil, catalog.ErrUnavailable
		}
		clOr := sq.Or{cl1, sq.Eq{"o.id": f.ClassID}}
		if f.Kind == "teacher" {
			aTeacherRedirect, err := colInRedirectUnion("a.teacher_id", "o.id::text", false)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			aClassRedirect, err := colInRedirectParam("a.class_id", f.ClassID)
			if err != nil {
				return nil, catalog.ErrUnavailable
			}
			clOr = append(clOr, existsSubquery(
				sq.Select("1").From("catalog.objects a").
					Where("a.kind = 'assignment'").
					Where(aTeacherRedirect).
					Where(aClassRedirect),
			))
		}
		sb = sb.Where(clOr)
	}

	var err error
	sb, err = applyDirectoryCandidates(sb, f)
	if err != nil {
		return nil, catalog.ErrUnavailable
	}
	if vis := teacherVisibilityExpr("o", t.requireTeacherDirectory); vis != nil {
		sb = sb.Where(vis)
	}
	sb = sb.OrderBy(order).Limit(uint64(f.Limit + 1))

	query, args, err := sb.ToSql()
	if err != nil {
		return nil, catalog.ErrUnavailable
	}
	return t.queryObjects(query, args...)
}

func (t *transaction) Lookup(ids []string) ([]catalog.Object, error) {
	if t.projectionRead {
		return t.projectedLookup(ids, true)
	}
	if catalog.TeacherMaintenanceRead(t.ctx) {
		rows, err := t.q.LookupObjectsMaintenance(t.ctx, db.LookupObjectsMaintenanceParams{
			Column1: ids,
			Column2: t.requireTeacherDirectory,
		})
		return decodeMany[catalog.Object](rows, err)
	}
	rows, err := t.q.LookupObjectsSource(t.ctx, db.LookupObjectsSourceParams{
		Column1: ids,
		Column2: t.requireTeacherDirectory,
	})
	return decodeMany[catalog.Object](rows, err)
}

func (t *transaction) Summary(object catalog.Object) (catalog.Summary, error) {
	if t.projectionRead {
		return t.projectedSummary(object)
	}
	if catalog.TeacherMaintenanceRead(t.ctx) {
		inSource, err := t.q.ObjectExistsCanonical(t.ctx, object.ID)
		if err != nil {
			return catalog.Summary{}, safe(err)
		}
		if !inSource {
			return t.projectedSummary(object)
		}
	}
	out := catalog.Summary{
		Object:     object,
		Categories: []catalog.Object{},
		Natures:    []catalog.Object{},
		Courses:    []catalog.Reference{},
		Teachers:   []catalog.Reference{},
	}
	refs, err := t.Lookup([]string{object.SchoolID, object.DepartmentID})
	if err != nil {
		return out, err
	}
	for _, ref := range refs {
		if ref.ID == object.SchoolID {
			out.School = ref
		}
		if ref.ID == object.DepartmentID {
			out.Department = &ref
		}
	}
	if out.School.ID == "" {
		return out, catalog.ErrUnavailable
	}
	id := object.ID
	if object.CanonicalID != "" {
		id = object.CanonicalID
	}
	if object.Kind == "course" {
		counts, err := t.q.GetSummaryCourseCounts(t.ctx, db.GetSummaryCourseCountsParams{
			Column1: id,
			Column2: t.requireTeacherDirectory,
		})
		if err != nil {
			return out, safe(err)
		}
		out.CourseCount = int(counts.CourseCount)
		out.TeacherCount = int(counts.TeacherCount)
		out.OfferingCount = int(counts.OfferingCount)
	} else if object.Kind == "teacher" {
		counts, err := t.q.GetSummaryTeacherCounts(t.ctx, db.GetSummaryTeacherCountsParams{
			Column1: id,
			Column2: t.requireTeacherDirectory,
		})
		if err != nil {
			return out, safe(err)
		}
		out.CourseCount = int(counts.CourseCount)
		out.TeacherCount = int(counts.TeacherCount)
		out.OfferingCount = int(counts.OfferingCount)
	}
	if object.Kind == "course" {
		rawRefs, err := t.q.ListSummaryClassifications(t.ctx, id)
		refs, err = decodeMany[catalog.Object](rawRefs, err)
		if err != nil {
			return out, err
		}
		if len(refs) > 1000 {
			return out, catalog.ErrUnavailable
		}
		for _, ref := range refs {
			if ref.Kind == "category" {
				out.Categories = append(out.Categories, ref)
			} else {
				out.Natures = append(out.Natures, ref)
			}
		}
		rawTeachers, err := t.q.ListSummaryCourseTeachers(t.ctx, db.ListSummaryCourseTeachersParams{
			Column1: id,
			Column2: t.requireTeacherDirectory,
		})
		out.Teachers, err = decodeMany[catalog.Reference](rawTeachers, err)
		if err != nil {
			return out, err
		}
	} else if object.Kind == "teacher" {
		rawCourses, err := t.q.ListSummaryTeacherCourses(t.ctx, id)
		out.Courses, err = decodeMany[catalog.Reference](rawCourses, err)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

func (t *transaction) OwnScheduleMeetings(owner, school string, ids []string, limit, through int) ([]catalog.EnrollmentMeeting, error) {
	rows, err := t.q.ListOwnScheduleMeetings(t.ctx, db.ListOwnScheduleMeetingsParams{
		Subject:  owner,
		Column2:  ids,
		Limit:    int32(limit),
		SchoolID: school,
		Column5:  int32(through),
		Column6:  int32(catalog.FirstTermOrderKeyFor(t.ctx)),
	})
	return decodeMany[catalog.EnrollmentMeeting](rows, err)
}
