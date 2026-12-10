package postgres

import (
	"encoding/json"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres/internal/db"
)

// Read only this page's live source and control metadata. An independent
// profile can publish a manually approved portrait without a matched site.
func (t *transaction) directoryPhotos(school string, ids []string) (map[string]*c.TeacherHomepagePhoto, error) {
	list, err := t.TeacherHomepageAllowlist(school)
	if err != nil {
		return nil, err
	}
	list = list.Effective()
	rows, err := t.q.ListDirectoryPhotos(t.ctx, db.ListDirectoryPhotosParams{
		SchoolID: school,
		Column2:  ids,
	})
	if err != nil {
		return nil, safe(err)
	}
	photos := make(map[string]*c.TeacherHomepagePhoto, len(ids))
	for _, row := range rows {
		controls := c.TeacherHomepageControls{
			PageVisibility: row.PageVisibility,
			Independent:    row.Independent,
		}
		if json.Unmarshal(row.Rules, &controls.Rules) != nil {
			return nil, c.ErrUnavailable
		}
		photo := c.DirectoryTeacherAvatar(row.ID, controls, list, row.Matched, row.SourcePhotoID)
		if photo != nil && (photo.ID == row.SourcePhotoID || photo.ID == row.ApprovedPhotoID) {
			photos[row.ID] = photo
		}
	}
	return photos, nil
}
