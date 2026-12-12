package httpapi

import (
	"encoding/json"
	"net/http"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-platform/transport"
)

func (h Handler) filterOptions(w http.ResponseWriter, r *http.Request) {
	p, ok := h.principal(w, r)
	if !ok {
		return
	}
	for key := range r.URL.Query() {
		if key != "kind" && key != "school_id" {
			respond(w, r, nil, c.ErrInput)
			return
		}
	}
	var school string
	payload, e := h.Service.ReadFilterOptionsEncoded(c.WithResolvedSchool(r.Context(), &school), p, r.URL.Query().Get("kind"), r.URL.Query().Get("school_id"))
	if e != nil {
		respond(w, r, nil, e)
		return
	}
	transport.RespondConditionalBytes(w, r, "catalog/filter-options:"+p.Subject+":"+school+":"+r.URL.RawQuery, false, payload)
}
func (h Handler) teacherRefreshRoutes(m *http.ServeMux) {
	const root = "/api/v1/catalog/admin/schools/{school_id}/teacher-sites"
	h.teacherRefreshScheduleRoutes(m, root+"/refresh-schedule")
	m.HandleFunc("GET "+root+"/refresh", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		v, e := h.Service.TeacherRefreshStatus(r.Context(), p, r.PathValue("school_id"))
		respondPrivate(w, r, v, e)
	})
	m.HandleFunc("POST "+root+"/refresh", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		var in struct {
			Mode string `json:"mode"`
		}
		if e := decode(w, r, &in); e != nil {
			respond(w, r, nil, e)
			return
		}
		v, e := h.Service.QueueTeacherRefresh(r.Context(), p, r.PathValue("school_id"), in.Mode, "manual", r.Header.Get("Idempotency-Key"))
		if e != nil {
			respond(w, r, nil, e)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(v)
	})
	m.HandleFunc("GET "+root+"/unmatched", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		n, e := limit(r)
		if e != nil {
			respond(w, r, nil, e)
			return
		}
		q := r.URL.Query()
		v, e := h.Service.SearchUnmatchedTeacherSites(r.Context(), p, c.UnmatchedTeacherSiteQuery{
			SchoolID: r.PathValue("school_id"),
			Reason:   q.Get("reason"),
			Query:    q.Get("q"),
			After:    q.Get("after"),
			Limit:    n,
		})
		respondPrivate(w, r, v, e)
	})
}
