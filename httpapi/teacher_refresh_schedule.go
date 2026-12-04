package httpapi

import (
	"net/http"

	c "github.com/StuHelper/stuhelper-catalog"
)

func (h Handler) teacherRefreshScheduleRoutes(m *http.ServeMux, path string) {
	m.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		if len(r.URL.Query()) != 0 {
			respond(w, nil, c.ErrInput)
			return
		}
		v, err := h.Service.ReadTeacherRefreshSchedule(r.Context(), p, r.PathValue("school_id"))
		respond(w, v, err)
	})
	m.HandleFunc("PUT "+path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		var in struct {
			ExpectedRevision *int64 `json:"expected_revision"`
			Policy           struct {
				Enabled       *bool `json:"enabled"`
				Days          []int `json:"days"`
				StartMinute   *int  `json:"start_minute"`
				WindowMinutes *int  `json:"window_minutes"`
			} `json:"policy"`
		}
		if err := decode(w, r, &in); err != nil {
			respond(w, nil, err)
			return
		}
		keys := r.Header.Values("Idempotency-Key")
		if len(keys) != 1 || in.ExpectedRevision == nil || in.Policy.Enabled == nil || in.Policy.StartMinute == nil || in.Policy.WindowMinutes == nil {
			respond(w, nil, c.ErrInput)
			return
		}
		v, err := h.Service.SetTeacherRefreshSchedule(r.Context(), p, r.PathValue("school_id"), keys[0], c.TeacherRefreshScheduleInput{
			ExpectedRevision: *in.ExpectedRevision,
			Policy: c.TeacherRefreshSchedulePolicy{
				Enabled: *in.Policy.Enabled, Days: in.Policy.Days, StartMinute: *in.Policy.StartMinute, WindowMinutes: *in.Policy.WindowMinutes,
			},
		})
		respond(w, v, err)
	})
}
