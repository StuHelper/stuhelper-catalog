package postgres

import (
	"slices"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) SummaryAliases(school, kind string) (map[string]string, error) {
	out := map[string]string{}
	if t.projectionRead {
		rows, err := t.q.ListSummaryAliasesProjected(t.ctx, db.ListSummaryAliasesProjectedParams{
			SchoolID: school,
			Kind:     kind,
		})
		if err != nil {
			return nil, safe(err)
		}
		if len(rows) > 100000 {
			return nil, c.ErrUnavailable
		}
		for _, r := range rows {
			out[r.AliasID] = r.CanonicalID
		}
		return out, nil
	}
	rows, err := t.q.ListSummaryAliasesSource(t.ctx, db.ListSummaryAliasesSourceParams{
		SchoolID: school,
		Kind:     kind,
	})
	if err != nil {
		return nil, safe(err)
	}
	if len(rows) > 100000 {
		return nil, c.ErrUnavailable
	}
	for _, r := range rows {
		out[r.AliasID] = r.CanonicalID
	}
	return out, nil
}

func (t *transaction) AliasesForTargets(school string, ids []string) (map[string][]string, error) {
	groups := make(map[string][]string, len(ids))
	for _, id := range ids {
		groups[id] = []string{id}
	}
	appendPair := func(canonical, alias string) error {
		if canonical != alias {
			groups[canonical] = append(groups[canonical], alias)
		}
		if len(groups[canonical]) > 1000 {
			return c.ErrUnavailable
		}
		return nil
	}
	switch {
	case c.TeacherMaintenanceRead(t.ctx):
		rows, err := t.q.ListAliasesForTargetsMaintenance(t.ctx, db.ListAliasesForTargetsMaintenanceParams{
			Column1:  ids,
			SchoolID: school,
		})
		if err != nil {
			return nil, safe(err)
		}
		for _, r := range rows {
			if err := appendPair(r.CanonicalID, r.AliasID); err != nil {
				return nil, err
			}
		}
	case t.projectionRead:
		rows, err := t.q.ListAliasesForTargetsProjected(t.ctx, db.ListAliasesForTargetsProjectedParams{
			Column1:  ids,
			SchoolID: school,
		})
		if err != nil {
			return nil, safe(err)
		}
		for _, r := range rows {
			if err := appendPair(r.CanonicalID, r.AliasID); err != nil {
				return nil, err
			}
		}
	default:
		rows, err := t.q.ListAliasesForTargetsSource(t.ctx, ids)
		if err != nil {
			return nil, safe(err)
		}
		for _, r := range rows {
			if err := appendPair(r.CanonicalID, r.AliasID); err != nil {
				return nil, err
			}
		}
	}
	for _, group := range groups {
		slices.Sort(group)
	}
	return groups, nil
}
