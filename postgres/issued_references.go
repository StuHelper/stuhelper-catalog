package postgres

import (
	"context"
	"strings"

	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
	"github.com/StuHelper/stuhelper-catalog/publicids"
)

var _ publicids.IssuedReferences = (*Repository)(nil)

// CheckIssuedReferences checks the assembled HTTP translator's runtime role and
// detects a rollout where the Catalog owner has not run the migration yet.
func (r *Repository) CheckIssuedReferences(ctx context.Context) error {
	ready, err := db.New(r.Pool).CheckIssuedReferences(ctx)
	if err != nil || !ready {
		return catalog.ErrUnavailable
	}
	return nil
}

func (r *Repository) PublicReferences(ctx context.Context, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.New(r.Pool).ListPublicReferences(ctx, db.ListPublicReferencesParams{
		Column1: publicids.IssuedReferencePrefix,
		Column2: ids,
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.ID] = row.Ref
	}
	return out, nil
}

func (r *Repository) InternalReferences(ctx context.Context, public []string) (map[string]string, error) {
	ids := make([]string, 0, len(public))
	for _, value := range public {
		if id, valid := strings.CutPrefix(value, publicids.IssuedReferencePrefix); valid {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := db.New(r.Pool).ListInternalReferences(ctx, db.ListInternalReferencesParams{
		Column1: publicids.IssuedReferencePrefix,
		Column2: ids,
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.Ref] = row.ID
	}
	return out, nil
}
