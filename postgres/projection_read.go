package postgres

import (
	"errors"

	sq "github.com/Masterminds/squirrel"
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

// Pending revocations are small, uncorrelated sets shared by the read's
// statement snapshot. Teaching can replace a lost website match while a
// deactivated or merged teacher is suppressed regardless of source.
func projectedVisibleExpr(alias string) sq.Sqlizer {
	revokedSub := sq.Select("unnest(homepage_revoked_ids)").
		From("catalog.projection_pending").
		Where("cardinality(homepage_revoked_ids) > 0")
	unavailSub := sq.Select("unnest(verified_teachers_unavailable_ids)").
		From("catalog.projection_pending").
		Where("cardinality(verified_teachers_unavailable_ids) > 0")
	return sq.And{
		sq.Expr(alias + ".visible"),
		sq.Or{
			sq.Expr(alias + ".kind <> 'teacher'"),
			sq.And{
				sq.Or{
					sq.Expr(alias + ".teaching"),
					revokedSub.Prefix(alias + ".id NOT IN (").Suffix(")"),
				},
				unavailSub.Prefix(alias + ".id NOT IN (").Suffix(")"),
			},
		},
	}
}

func (t *transaction) projectionVersionWithHomepageRevocations(school string) (version, pendingRevision int64, err error) {
	// Independent eligibility can change before any website review exists.
	// The pending timestamp versions the overlay and its filter cache.
	row, err := t.q.GetProjectionVersionWithRevocations(t.ctx, school)
	if err != nil {
		return 0, 0, c.ErrUnavailable
	}
	return row.Version, row.PendingRevision, nil
}

func (t *transaction) projectedObject(id string) (c.Object, error) {
	raw, err := t.q.GetProjectedObject(t.ctx, id)
	return decodeOne[c.Object](raw, err)
}

func (t *transaction) projectedLookup(ids []string, hidePendingRevocations bool) ([]c.Object, error) {
	rows, err := t.q.ListProjectedLookup(t.ctx, db.ListProjectedLookupParams{
		Column1: ids,
		Column2: hidePendingRevocations,
	})
	return decodeMany[c.Object](rows, err)
}

func (t *transaction) projectedSummary(object c.Object) (c.Summary, error) {
	raw, err := t.q.GetProjectedSummary(t.ctx, db.GetProjectedSummaryParams{
		SchoolID: object.SchoolID,
		Column2:  object.ID,
	})
	return decodeOne[c.Summary](raw, err)
}

func (t *transaction) projectedMarks(school string) (c.TeacherDirectoryResult, error) {
	raw, err := t.q.GetProjectedMarks(t.ctx, school)
	return decodeOne[c.TeacherDirectoryResult](raw, err)
}

func projectedCanonicalExpr(versionRef, id string) (string, []any, error) {
	subSQL, subArgs, err := sq.Select("canonical_id").
		From("catalog.projection_aliases a").
		Where("a.version = " + versionRef).
		Where(sq.Eq{"a.alias_id": id}).
		ToSql()
	if err != nil {
		return "", nil, err
	}
	return "COALESCE((" + subSQL + "), ?::text)", append(subArgs, id), nil
}

func (t *transaction) projectedList(f c.Filter) ([]c.Object, error) {
	if f.SchoolID != "" {
		if _, err := t.projectionVersion(f.SchoolID); err != nil {
			return nil, err
		}
	}
	sb := psql.Select("o.data || catalog.address_field(o.id)").
		From("catalog.projection_heads h").
		Join("catalog.projection_objects o ON o.version = h.version").
		Where(sq.Eq{"o.kind": f.Kind})

	if f.Kind == "teacher" {
		sb = sb.Where(projectedVisibleExpr("o"))
	} else {
		sb = sb.Where("o.visible")
	}
	if f.SchoolID != "" {
		sb = sb.Where(sq.Eq{"h.school_id": f.SchoolID})
	}
	if f.IDs != nil {
		sb = sb.Where(sq.Expr("o.id = ANY(?::text[])", f.IDs))
	}
	if f.Query != "" {
		sb = sb.Where(sq.Expr("catalog.matches_query(o.data, ?)", f.Query))
	}

	order := "o.id"
	if f.Kind == "term" {
		sb = sb.Where(sq.GtOrEq{"o.term_key": c.FirstTermOrderKeyFor(t.ctx)})
		order = "o.term_key DESC, o.id"
	}
	if f.Kind == "department" {
		order = `COALESCE(o.department_sort_order, 2147483647), o.name COLLATE "C", o.id`
	}
	if f.After != "" {
		if f.Kind == "term" {
			prevSQL, prevArgs, err := sq.Select("term_key").From("catalog.projection_objects prev").Where("prev.version = o.version").Where(sq.Eq{"prev.id": f.After}).ToSql()
			if err != nil {
				return nil, c.ErrUnavailable
			}
			sb = sb.Where(sq.Or{
				sq.Expr("o.term_key < ("+prevSQL+")", prevArgs...),
				sq.And{
					sq.Expr("o.term_key = ("+prevSQL+")", prevArgs...),
					sq.Gt{"o.id": f.After},
				},
			})
		} else if f.Kind == "department" {
			prevSub := sq.Select(`COALESCE(prev.department_sort_order, 2147483647)`, `prev.name COLLATE "C"`, "prev.id").
				From("catalog.projection_objects prev").
				Where("prev.version = o.version").
				Where(sq.Eq{"prev.id": f.After})
			sb = sb.Where(prevSub.Prefix(`(COALESCE(o.department_sort_order, 2147483647), o.name COLLATE "C", o.id) > (`).Suffix(")"))
		} else {
			sb = sb.Where(sq.Gt{"o.id": f.After})
		}
	}

	relation := map[string]string{
		"course":      "v.course_id = o.id",
		"teacher":     "o.id = ANY(v.teacher_ids)",
		"term":        "v.term_id = o.id",
		"term_course": "v.offering_id = o.id",
		"class":       "v.class_id = o.id",
		"assignment":  "v.class_id = o.class_id",
		"schedule":    "v.class_id = o.class_id",
	}[f.Kind]
	variantSub := sq.Select("1").From("catalog.projection_variants v").Where("v.version = o.version")
	if relation != "" {
		variantSub = variantSub.Where(relation)
	}
	hasVariantCond := false
	for _, field := range []struct{ column, value string }{
		{"course_id", f.CourseID},
		{"term_id", f.TermID},
		{"offering_id", f.TermCourseID},
		{"class_id", f.ClassID},
	} {
		if field.value != "" {
			cSQL, cArgs, err := projectedCanonicalExpr("o.version", field.value)
			if err != nil {
				return nil, c.ErrUnavailable
			}
			variantSub = variantSub.Where(sq.Expr("v."+field.column+" = "+cSQL, cArgs...))
			hasVariantCond = true
		}
	}
	if f.CourseID != "" && (f.Kind == "term" || f.Kind == "teacher") {
		variantSub = variantSub.Where("v.offering_id <> ''").Where(sq.GtOrEq{"v.term_key": c.FirstTermOrderKeyFor(t.ctx)})
		hasVariantCond = true
	}
	for _, field := range []struct{ column, value string }{
		{"department_id", f.DepartmentID},
		{"category_id", f.CategoryID},
		{"nature_id", f.NatureID},
	} {
		if field.value != "" {
			cSQL, cArgs, err := projectedCanonicalExpr("o.version", field.value)
			if err != nil {
				return nil, c.ErrUnavailable
			}
			if f.Kind == "teacher" {
				sb = sb.Where(sq.Expr("o."+field.column+" = "+cSQL, cArgs...))
			} else {
				variantSub = variantSub.Where(sq.Expr("v."+field.column+" = "+cSQL, cArgs...))
				hasVariantCond = true
			}
		}
	}
	if f.CategoryID != "" && f.Kind == "course" {
		optSub := sq.Select("id").From("catalog.projection_options").Where("version = o.version AND owner_kind = 'course' AND kind = 'category'")
		variantSub = variantSub.Where(optSub.Prefix("v.category_id IN (").Suffix(")"))
		hasVariantCond = true
	}
	if f.TeacherID != "" {
		cSQL, cArgs, err := projectedCanonicalExpr("o.version", f.TeacherID)
		if err != nil {
			return nil, c.ErrUnavailable
		}
		if f.Kind == "teacher" {
			sb = sb.Where(sq.Expr("o.id = "+cSQL, cArgs...))
		} else {
			variantSub = variantSub.Where(sq.Expr("v.teacher_ids @> ARRAY["+cSQL+"]::text[]", cArgs...))
			hasVariantCond = true
			if f.Kind == "assignment" {
				sb = sb.Where(sq.Expr("o.teacher_id = "+cSQL, cArgs...))
			}
		}
	}
	if hasVariantCond {
		if relation == "" {
			return []c.Object{}, nil
		}
		sb = sb.Where(existsSubquery(variantSub))
	}

	query, args, err := sb.OrderBy(order).Limit(uint64(f.Limit + 1)).ToSql()
	if err != nil {
		return nil, c.ErrUnavailable
	}
	return t.queryObjects(query, args...)
}

func (t *transaction) projectedFilterOptions(kind, school string) (c.FilterOptions, error) {
	raw, err := t.q.GetProjectedFilterOptions(t.ctx, db.GetProjectedFilterOptionsParams{
		SchoolID: school,
		Column2:  kind,
	})
	out, err := decodeOne[c.FilterOptions](raw, err)
	if errors.Is(err, c.ErrNotFound) {
		err = c.ErrUnavailable
	}
	return out, err
}
