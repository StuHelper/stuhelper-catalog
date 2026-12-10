package postgres

import (
	"context"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

var _ c.TeacherHomepageRequestTransaction = (*transaction)(nil)

// School and account ownership are stored separately so the public DTO cannot
// accidentally serialize the authenticated submitter.
type storedTeacherHomepageRequest struct {
	Request   c.TeacherHomepageRequest `json:"request"`
	SchoolID  string                   `json:"school_id"`
	Submitter string                   `json:"submitter"`
}

func (r storedTeacherHomepageRequest) request() c.TeacherHomepageRequest {
	r.Request.SchoolID = r.SchoolID
	r.Request.Submitter = r.Submitter
	r.Request.CreatedAt = r.Request.CreatedAt.UTC()
	if r.Request.ResolvedAt != nil {
		at := r.Request.ResolvedAt.UTC()
		r.Request.ResolvedAt = &at
	}
	return r.Request
}

func (t *transaction) InsertTeacherHomepageRequest(in c.TeacherHomepageRequest) error {
	data, err := encodeJSON(in)
	if err != nil {
		return err
	}
	// Private requests remain available after a homepage is suppressed or a
	// source disappears. Their target is the directory teacher itself.
	count, err := t.q.InsertTeacherHomepageRequest(t.ctx, db.InsertTeacherHomepageRequestParams{
		ID:        in.ID,
		SchoolID:  in.SchoolID,
		ID_2:      in.TeacherID,
		Submitter: in.Submitter,
		CreatedAt: ts(in.CreatedAt),
		Data:      data,
	})
	if err != nil {
		return safe(err)
	}
	if count == 0 {
		return c.ErrNotFound
	}
	return nil
}

func (t *transaction) GetTeacherHomepageRequest(school, id string) (c.TeacherHomepageRequest, error) {
	raw, err := t.q.GetTeacherHomepageRequestBySchool(t.ctx, db.GetTeacherHomepageRequestBySchoolParams{
		SchoolID: school,
		ID:       id,
	})
	stored, err := decodeOne[storedTeacherHomepageRequest](raw, err)
	return stored.request(), err
}

func (t *transaction) ReadTeacherHomepageRequestForOwner(owner, id string) (c.TeacherHomepageRequest, error) {
	raw, err := t.q.GetTeacherHomepageRequestByOwner(t.ctx, db.GetTeacherHomepageRequestByOwnerParams{
		Submitter: owner,
		ID:        id,
	})
	stored, err := decodeOne[storedTeacherHomepageRequest](raw, err)
	return stored.request(), err
}

func (t *transaction) FindTeacherHomepageRequest(id string) (c.TeacherHomepageRequestRef, error) {
	row, err := t.q.FindTeacherHomepageRequestRef(t.ctx, id)
	if err != nil {
		return c.TeacherHomepageRequestRef{}, safe(err)
	}
	return c.TeacherHomepageRequestRef{
		ID:        row.ID,
		SchoolID:  row.SchoolID,
		TeacherID: row.TeacherID,
		Submitter: row.Submitter,
		Status:    row.Status,
		Revision:  row.Revision,
	}, nil
}

func (t *transaction) ReadTeacherHomepageRequestsForOwner(owner string, ids []string) ([]c.TeacherHomepageRequestRef, error) {
	if len(ids) > 100 {
		return nil, c.ErrInput
	}
	rows, err := t.q.ListTeacherHomepageRequestRefsForOwner(t.ctx, db.ListTeacherHomepageRequestRefsForOwnerParams{
		Submitter: owner,
		Column2:   ids,
	})
	if err != nil {
		return nil, safe(err)
	}
	out := make([]c.TeacherHomepageRequestRef, 0, len(rows))
	for _, row := range rows {
		out = append(out, c.TeacherHomepageRequestRef{
			ID:        row.ID,
			SchoolID:  row.SchoolID,
			TeacherID: row.TeacherID,
			Submitter: row.Submitter,
			Status:    row.Status,
			Revision:  row.Revision,
		})
	}
	return out, nil
}

func (t *transaction) TeacherHomepageRequestsSince(submitter string, since time.Time, limit int) (int, error) {
	if submitter == "" || since.IsZero() || limit < 1 || limit > 100 {
		return 0, c.ErrInput
	}
	count, err := t.q.CountTeacherHomepageRequestsSince(t.ctx, db.CountTeacherHomepageRequestsSinceParams{
		Submitter: submitter,
		CreatedAt: ts(since),
		Limit:     int32(limit),
	})
	return int(count), safe(err)
}

func (t *transaction) SaveTeacherHomepageRequestPhoto(school, requestID string, photo c.TeacherHomepageImage) error {
	return t.writeTeacherImage(c.TeacherImageKey{Kind: c.RequestPortrait, School: school, OwnerID: requestID, Digest: photo.ID}, photo.Bytes, func(inline []byte) error {
		count, err := t.q.InsertTeacherHomepageRequestPhoto(t.ctx, db.InsertTeacherHomepageRequestPhotoParams{
			SchoolID:  school,
			ID:        requestID,
			PhotoID:   photo.ID,
			MediaType: photo.MediaType,
			Width:     int32(photo.Width),
			Height:    int32(photo.Height),
			Data:      inline,
		})
		if err != nil {
			return safe(err)
		}
		if count == 0 {
			return c.ErrNotFound
		}
		return nil
	})
}

func (t *transaction) ReadTeacherHomepageRequestPhoto(school, requestID string) (c.TeacherHomepageImage, error) {
	out, err := t.TeacherHomepageRequestPhotoMetadata(school, requestID)
	if err != nil {
		return out, err
	}
	return t.readImage(c.TeacherImageKey{Kind: c.RequestPortrait, School: school, OwnerID: requestID, Digest: out.ID}, out)
}

func (t *transaction) TeacherHomepageRequestPhotoMetadata(school, requestID string) (c.TeacherHomepageImage, error) {
	row, err := t.q.GetTeacherHomepageRequestPhotoMeta(t.ctx, db.GetTeacherHomepageRequestPhotoMetaParams{
		SchoolID: school,
		ID:       requestID,
	})
	if err != nil {
		return c.TeacherHomepageImage{}, safe(err)
	}
	return c.TeacherHomepageImage{
		ID:        row.PhotoID,
		MediaType: row.MediaType,
		Width:     int(row.Width),
		Height:    int(row.Height),
	}, nil
}

func (t *transaction) LinkTeacherHomepageRequestReplay(requestID, replayKey string) error {
	return safe(t.q.LinkTeacherHomepageRequestReplay(t.ctx, db.LinkTeacherHomepageRequestReplayParams{
		RequestID: requestID,
		Key:       replayKey,
	}))
}

func teacherHomepageRequests(rows []storedTeacherHomepageRequest) []c.TeacherHomepageRequest {
	items := make([]c.TeacherHomepageRequest, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.request())
	}
	return items
}

func (t *transaction) ListTeacherHomepageRequests(q c.TeacherHomepageRequestQuery) ([]c.TeacherHomepageRequest, int64, bool, error) {
	var afterCreatedAt *time.Time
	if !q.AfterCreatedAt.IsZero() {
		afterCreatedAt = &q.AfterCreatedAt
	}
	raw, err := t.q.ListTeacherHomepageRequestsPage(t.ctx, db.ListTeacherHomepageRequestsPageParams{
		SchoolID: q.SchoolID,
		Column2:  q.TeacherID,
		Column3:  q.Submitter,
		Column4:  q.Status,
		Column5:  tsPtr(afterCreatedAt),
		Column6:  q.After,
		Column7:  int32(q.Limit),
		Column8:  3 << 20,
	})
	result, err := decodeOne[struct {
		Items []storedTeacherHomepageRequest `json:"items"`
		Total int64                          `json:"total"`
		More  bool                           `json:"more"`
	}](raw, err)
	if err != nil {
		return nil, 0, false, err
	}
	return teacherHomepageRequests(result.Items), result.Total, result.More, nil
}

func (t *transaction) ResolveTeacherHomepageRequest(in c.TeacherHomepageRequest) error {
	// Keep the original request immutable. Only its pending row at the
	// expected revision can be resolved by the school's write transaction.
	count, err := t.q.ResolveTeacherHomepageRequest(t.ctx, db.ResolveTeacherHomepageRequestParams{
		SchoolID:   in.SchoolID,
		ID:         in.ID,
		TeacherID:  in.TeacherID,
		Status:     in.Status,
		Revision:   in.Revision,
		ResolvedAt: tsPtr(in.ResolvedAt),
		Column7:    in.ResolutionNote,
	})
	if err != nil {
		return safe(err)
	}
	if count == 0 {
		return c.ErrConflict
	}
	return nil
}

// PruneTeacherHomepageRequests uses the isolated maintenance connection. The
// database owns the UTC retention deadline and the bounded deletion batch.
func (r *Repository) PruneTeacherHomepageRequests(ctx context.Context) (int64, error) {
	removed, err := db.New(r.Pool).CleanupTeacherHomepageRequests(ctx)
	return removed, safe(err)
}
