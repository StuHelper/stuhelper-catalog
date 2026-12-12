package postgres

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) HasTaught(teachers []string, course string) (bool, error) {
	if t.projectionRead {
		yes, err := t.q.HasAnyProjectionHeads(t.ctx)
		if err != nil {
			return false, safe(err)
		}
		if !yes {
			return false, c.ErrUnavailable
		}
		yes, err = t.q.HasTaughtProjected(t.ctx, db.HasTaughtProjectedParams{
			Column1: teachers,
			Column2: course,
		})
		return yes, safe(err)
	}
	yes, err := t.q.HasTaughtSource(t.ctx, db.HasTaughtSourceParams{
		Column1: teachers,
		Column2: course,
	})
	return yes, safe(err)
}
