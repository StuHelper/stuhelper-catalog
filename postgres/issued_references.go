package postgres

import (
	"context"
	"strings"

	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/publicids"
)

var _ publicids.IssuedReferences = (*Repository)(nil)

// CheckIssuedReferences checks the assembled HTTP translator's runtime role and
// detects a rollout where the Catalog owner has not run the migration yet.
func (r *Repository) CheckIssuedReferences(ctx context.Context) error {
	var ready bool
	err := r.DB.QueryRowContext(ctx, `SELECT
 has_column_privilege(current_user,'catalog.objects','public_reference','SELECT')
 AND EXISTS(SELECT FROM pg_trigger WHERE tgrelid='catalog.objects'::regclass
  AND tgname='issue_public_object_reference' AND tgenabled IN ('O','A'))`).Scan(&ready)
	if err != nil || !ready {
		return catalog.ErrUnavailable
	}
	return nil
}

func (r *Repository) PublicReferences(ctx context.Context, ids []string) (map[string]string, error) {
	return r.readReferencePairs(ctx, `SELECT id,COALESCE($1||public_reference::text,id) FROM catalog.objects
 WHERE id=ANY($2::text[]) AND (public_reference IS NOT NULL OR kind='school')`, ids)
}

func (r *Repository) InternalReferences(ctx context.Context, public []string) (map[string]string, error) {
	ids := make([]string, 0, len(public))
	for _, value := range public {
		if id, valid := strings.CutPrefix(value, publicids.IssuedReferencePrefix); valid {
			ids = append(ids, id)
		}
	}
	return r.readReferencePairs(ctx, `SELECT $1||public_reference::text,id FROM catalog.objects WHERE public_reference=ANY(($2::text[])::uuid[])`, ids)
}

func (r *Repository) readReferencePairs(ctx context.Context, query string, ids []string) (map[string]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := r.DB.QueryContext(ctx, query, publicids.IssuedReferencePrefix, ids)
	if err != nil {
		return nil, safe(err)
	}
	defer rows.Close()
	out := make(map[string]string, len(ids))
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, safe(err)
		}
		out[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, safe(err)
	}
	return out, nil
}
