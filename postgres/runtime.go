package postgres

import (
	"context"

	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

// CheckRuntime rejects migration identities and privileges crossing module schemas.
func (r *Repository) CheckRuntime(ctx context.Context) error {
	q := db.New(r.Pool)
	unsafe, err := q.CheckRuntimeBase(ctx)
	if err != nil || unsafe {
		return catalog.ErrUnavailable
	}
	if r.RequireTeacherDirectory {
		ready, err := q.CheckRuntimeTeacherDirectory(ctx)
		if err != nil || !ready {
			return catalog.ErrUnavailable
		}
	}
	if r.RequireDirectoryProjection {
		ready, err := q.CheckRuntimeProjectionTables(ctx)
		if err != nil || !ready {
			return catalog.ErrUnavailable
		}
		ready, err = q.CheckRuntimeProjectionCols(ctx)
		if err != nil || !ready {
			return catalog.ErrUnavailable
		}
	}
	return nil
}
