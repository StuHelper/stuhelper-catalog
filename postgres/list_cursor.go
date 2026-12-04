package postgres

import (
	"context"

	"github.com/StuHelper/stuhelper-catalog"
)

// ListCursorKey returns this database's stable key for public list continuations.
func (r *Repository) ListCursorKey(ctx context.Context) ([]byte, error) {
	var key []byte
	err := r.DB.QueryRowContext(ctx, `SELECT key FROM catalog.list_cursor_key WHERE singleton`).Scan(&key)
	if err != nil || len(key) != 32 {
		return nil, catalog.ErrUnavailable
	}
	return key, nil
}
