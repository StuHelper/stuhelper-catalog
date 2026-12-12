package httpapi

import (
	c "github.com/StuHelper/stuhelper-catalog"
	"net/http"
)

func (h Handler) operationRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/catalog/course-identities", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		var in c.CourseIdentities
		if err := decode(w, r, &in); err != nil {
			respond(w, r, nil, err)
			return
		}
		out, err := h.Service.ApplyCourseIdentities(r.Context(), p, r.Header.Get("Idempotency-Key"), in)
		respond(w, r, out, err)
	})
	m.HandleFunc("GET /api/v1/catalog/addresses/{kind}/{address}", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		v, e := h.Service.ReadAddress(r.Context(), p, r.PathValue("kind"), r.PathValue("address"))
		respondPrivate(w, r, v, e)
	})
	m.HandleFunc("GET /api/v1/catalog/objects/{id}/resolution", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		v, e := h.Service.ReadResolution(r.Context(), p, r.PathValue("id"))
		respondPrivate(w, r, v, e)
	})
	for _, operation := range []string{"merge-preview", "merge"} {
		m.HandleFunc("POST /api/v1/catalog/objects/{id}/"+operation, func(w http.ResponseWriter, r *http.Request) {
			p, ok := h.principal(w, r)
			if !ok {
				return
			}
			var in c.MergeInput
			if e := decode(w, r, &in); e != nil {
				respond(w, r, nil, e)
				return
			}
			if operation == "merge-preview" {
				if key := r.Header.Get("Idempotency-Key"); key != "" && !c.ValidKey(key) {
					respond(w, r, nil, c.ErrInput)
					return
				}
				v, e := h.Service.PreviewMerge(r.Context(), p, r.PathValue("id"), in)
				respond(w, r, v, e)
			} else {
				v, e := h.Service.Merge(r.Context(), p, r.PathValue("id"), r.Header.Get("Idempotency-Key"), in)
				respond(w, r, v, e)
			}
		})
	}
	m.HandleFunc("POST /api/v1/catalog/objects/{id}/state", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		var body struct {
			Revision int64 `json:"revision"`
			Inactive *bool `json:"inactive"`
		}
		if e := decode(w, r, &body); e != nil {
			respond(w, r, nil, e)
			return
		}
		if body.Inactive == nil {
			respond(w, r, nil, c.ErrInput)
			return
		}
		in := c.ObjectState{Revision: body.Revision, Inactive: *body.Inactive}
		v, e := h.Service.SetState(r.Context(), p, r.PathValue("id"), r.Header.Get("Idempotency-Key"), in)
		respond(w, r, v, e)
	})
	m.HandleFunc("POST /api/v1/catalog/imports/preview", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		if key := r.Header.Get("Idempotency-Key"); key != "" && !c.ValidKey(key) {
			respond(w, r, nil, c.ErrInput)
			return
		}
		var in c.Import
		if e := decode(w, r, &in); e != nil {
			respond(w, r, nil, e)
			return
		}
		v, e := h.Service.PreviewImport(r.Context(), p, in)
		respond(w, r, v, e)
	})
	m.HandleFunc("POST /api/v1/catalog/imports/confirm", func(w http.ResponseWriter, r *http.Request) {
		p, ok := h.principal(w, r)
		if !ok {
			return
		}
		var in c.Import
		if e := decode(w, r, &in); e != nil {
			respond(w, r, nil, e)
			return
		}
		if in.PreviewToken == "" {
			respond(w, r, nil, c.ErrInput)
			return
		}
		v, e := h.Service.Import(r.Context(), p, r.Header.Get("Idempotency-Key"), in)
		respond(w, r, v, e)
	})
}
