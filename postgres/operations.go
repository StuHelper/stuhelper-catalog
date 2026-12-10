package postgres

import (
	"errors"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

func (t *transaction) PublicObject(id string) (c.Object, error) {
	if t.projectionRead {
		return t.projectedObject(id)
	}
	raw, err := t.q.GetPublicObject(t.ctx, db.GetPublicObjectParams{
		Column1: id,
		Column2: t.requireTeacherDirectory,
	})
	obj, err := decodeOne[c.Object](raw, err)
	if errors.Is(err, c.ErrNotFound) && c.TeacherMaintenanceRead(t.ctx) {
		return t.maintenanceProjectedObject(id)
	}
	return obj, err
}

func (t *transaction) maintenanceProjectedObject(id string) (c.Object, error) {
	raw, err := t.q.GetMaintenanceProjectedObject(t.ctx, id)
	return decodeOne[c.Object](raw, err)
}

func (t *transaction) projectedResolveIDs(object c.Object) ([]string, error) {
	canonical := object.ID
	if object.CanonicalID != "" {
		canonical = object.CanonicalID
	}
	out, err := t.q.ListProjectedResolveIDs(t.ctx, db.ListProjectedResolveIDsParams{
		Column1: object.SchoolID,
		Column2: canonical,
	})
	if err != nil {
		return nil, safe(err)
	}
	if len(out) > 1000 {
		return nil, c.ErrUnavailable
	}
	if out == nil {
		return []string{}, nil
	}
	return out, nil
}

func (t *transaction) ResolveIDs(id string) ([]string, error) {
	if t.projectionRead {
		object, err := t.projectedObject(id)
		if err != nil {
			return nil, err
		}
		return t.projectedResolveIDs(object)
	}
	out, e := t.q.ListResolveIDs(t.ctx, id)
	if e != nil {
		return nil, safe(e)
	}
	if len(out) > 1000 {
		return nil, c.ErrUnavailable
	}
	if len(out) == 0 && c.TeacherMaintenanceRead(t.ctx) {
		object, err := t.maintenanceProjectedObject(id)
		if err != nil {
			if errors.Is(err, c.ErrNotFound) {
				return []string{}, nil
			}
			return nil, err
		}
		return t.projectedResolveIDs(object)
	}
	if out == nil {
		return []string{}, nil
	}
	return out, nil
}

func (t *transaction) redirect(source, target string, at time.Time, reason string) error {
	if e := t.q.RepointRedirects(t.ctx, db.RepointRedirectsParams{CanonicalID: source, CanonicalID_2: target}); e != nil {
		return safe(e)
	}
	return safe(t.q.InsertRedirect(t.ctx, db.InsertRedirectParams{
		AliasID:     source,
		CanonicalID: target,
		Reason:      reason,
		CreatedAt:   ts(at),
	}))
}

func (t *transaction) MergeAliases(source, target, school string, at time.Time, reason string) (int, error) {
	if at.After(t.mutationTime) {
		t.mutationTime = at
	}
	if err := t.touchProjection(school); err != nil {
		return 0, err
	}
	count := 0
	if source != "" {
		if e := t.redirect(source, target, at, reason); e != nil {
			return 0, e
		}
		count++
	}
	// The raw relation keys are already unique. Canonical collisions can only
	// exist after a redirect; fresh source pages need no full-school window scan.
	redirected, e := t.q.HasSchoolRedirects(t.ctx, school)
	if e != nil {
		return 0, safe(e)
	}
	if !redirected {
		return count, nil
	}
	tcRows, e := t.q.ListDuplicateTermCourses(t.ctx, school)
	if e != nil {
		return 0, safe(e)
	}
	if len(tcRows) > 1000 {
		return 0, c.ErrUnavailable
	}
	for _, pair := range tcRows {
		if e = t.redirect(pair.ID, pair.Canonical, at, reason); e != nil {
			return 0, e
		}
		count++
	}
	asRows, e := t.q.ListDuplicateAssignments(t.ctx, school)
	if e != nil {
		return 0, safe(e)
	}
	if len(asRows) > 1000 {
		return 0, c.ErrUnavailable
	}
	for _, pair := range asRows {
		if e = t.redirect(pair.ID, pair.Canonical, at, reason); e != nil {
			return 0, e
		}
		count++
	}
	return count, nil
}

func (t *transaction) AddressObjectID(school, kind, address string) (string, error) {
	id, err := t.q.GetAddressObjectID(t.ctx, db.GetAddressObjectIDParams{
		SchoolID: school,
		Kind:     kind,
		Address:  address,
	})
	return id, safe(err)
}
