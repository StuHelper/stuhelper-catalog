package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) OwnedReferences(subject, school string, ids []string, through int) ([]string, error) {
	out, e := t.q.ListOwnedReferences(t.ctx, db.ListOwnedReferencesParams{
		Subject:  subject,
		Column2:  ids,
		SchoolID: school,
		Column4:  int32(through),
		Column5:  int32(c.FirstTermOrderKeyFor(t.ctx)),
	})
	if e != nil {
		return nil, safe(e)
	}
	if out == nil {
		return []string{}, nil
	}
	return out, nil
}

func (t *transaction) ReferenceNames(ids []string) ([]c.Reference, error) {
	rows, e := t.q.ListReferenceNames(t.ctx, ids)
	return decodeMany[c.Reference](rows, e)
}
