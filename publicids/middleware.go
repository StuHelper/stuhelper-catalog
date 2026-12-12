package publicids

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/StuHelper/stuhelper-platform/transport"
)

const (
	maxJSONBody     = 4 << 20
	maxJSONResponse = 64 << 20
)

// Middleware applies the translation only at the HTTP boundary. The caller
// chooses which API groups exchange Catalog references with browser clients.
func (c *Codec) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origValues := append([]string(nil), r.Header.Values("If-None-Match")...)
		origReq := r.Clone(r.Context())
		if len(origValues) > 1 {
			origReq.Header.Set("If-None-Match", strings.Join(origValues, ", "))
		}
		r, scope, err := c.request(r)
		if err != nil {
			if errors.Is(err, errReferenceStore) {
				httpError(w, origReq, http.StatusServiceUnavailable, "unavailable")
			} else {
				httpError(w, origReq, http.StatusBadRequest, "invalid_input")
			}
			return
		}
		response := &publicResponse{
			ResponseWriter: w,
			content:        c,
			scope:          scope,
			req:            origReq,
			ctx:            r.Context(),
		}
		// Inject a boundary ETag transformer so downstream RespondConditional*
		// handlers compare and emit HMAC-bound public ETags directly and
		// short-circuit 304 with zero DB load, buffering, or JSON encoding.
		ctx := transport.WithETagTransformer(r.Context(), func(upstreamETag string) string {
			tag := transport.FormatConditionalETag("publicids:"+scope, c.etagRevision(scope, upstreamETag))
			response.recordTransformedETag(tag)
			return tag
		})
		r = r.WithContext(ctx)
		response.ctx = ctx
		next.ServeHTTP(response, r)
		response.finish()
	})
}

func (c *Codec) request(r *http.Request) (*http.Request, string, error) {
	request := r.Clone(r.Context())
	query, err := url.ParseQuery(request.URL.RawQuery)
	if err != nil {
		return nil, "", err
	}
	favoriteList := request.URL.Path == "/api/v1/favorites/items" && query.Has("target_ids")
	if favoriteList {
		if len(query["target_ids"]) != 1 {
			return nil, "", errPublicReference
		}
		query["target_ids"] = favoriteTargets(request.URL.RawQuery)
	}
	if err := c.requestIssued(request.Context(), request.URL, query); err != nil {
		return nil, "", err
	}
	if err := mapURLPath(request.URL, c.internalID); err != nil {
		return nil, "", err
	}
	// The underlying route retains its own cursor validation. This scope also
	// stops an opaque token from being submitted to another route.
	scope := request.URL.Path
	for field, values := range query {
		for i, value := range values {
			switch {
			case favoriteList && field == "target_ids":
				if catalogKind(query.Get("kind")) {
					values[i], err = c.internalID(value)
				}
			case requestCursor(field, scope):
				values[i], err = c.internalCursor(scope, value)
			case referenceField(field) || (field == "after" && scope == "/api/v1/catalog/me/enrollments"):
				values[i], err = mapList(value, c.internalID)
			}
			if err != nil {
				return nil, "", err
			}
		}
	}
	if favoriteList {
		targets := query["target_ids"]
		query.Del("target_ids")
		for i, id := range targets {
			targets[i] = url.QueryEscape(id)
		}
		request.URL.RawQuery = strings.TrimPrefix(query.Encode()+"&target_ids="+strings.Join(targets, ","), "&")
	} else if len(query) > 0 {
		request.URL.RawQuery = query.Encode()
	}
	// Catalog import creates source identifiers and does not take identifiers
	// read from another public operation. It remains a privileged provider API.
	if request.Body == nil || request.Body == http.NoBody || !isJSON(request.Header.Get("Content-Type")) ||
		scope == "/api/v1/catalog/imports" || strings.HasPrefix(scope, "/api/v1/catalog/imports/") {
		return request, scope, nil
	}
	defer request.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(request.Body, maxJSONBody+1))
	if err != nil || len(payload) > maxJSONBody {
		return nil, "", errPublicReference
	}
	if len(payload) > 0 {
		payload, err = mapJSON(payload, func(data any) (any, bool, error) {
			return c.jsonIssued(request.Context(), scope, data, true)
		}, func(field, value string) (string, error) {
			if referenceField(field) {
				return c.internalID(value)
			}
			return value, nil
		})
		if err != nil {
			return nil, "", err
		}
	}
	request.Body = io.NopCloser(bytes.NewReader(payload))
	request.ContentLength = int64(len(payload))
	if request.Header.Get("Content-Length") != "" {
		request.Header.Set("Content-Length", strconv.Itoa(len(payload)))
	}
	return request, scope, nil
}

// The favorites API uses a literal comma between targets and %2C inside a
// target. ParseQuery already validated the escapes, but decoded both alike.
func favoriteTargets(raw string) []string {
	for pair := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(pair, "=")
		if name, _ := url.QueryUnescape(key); name == "target_ids" {
			ids := strings.Split(value, ",")
			for i, id := range ids {
				ids[i], _ = url.QueryUnescape(id)
			}
			return ids
		}
	}
	return nil
}

func requestCursor(field, scope string) bool {
	if field == "cursor" {
		return true
	}
	if field != "after" {
		return false
	}
	switch scope {
	case "/api/v1/catalog/me/enrollments",
		"/api/v1/verification/teacher-credentials",
		"/api/v1/admin/verification/teacher-credentials",
		"/api/v1/reviews/me/drafts",
		"/api/v1/reviews/me/votes",
		"/api/v1/moderation/tasks":
		return false
	default:
		return true
	}
}

func referenceField(field string) bool {
	switch field {
	case "id", "ids", "course", "teacher", "term", "department", "category", "nature", "target", "targets", "canonical", "reference", "references":
		return true
	}
	return strings.HasSuffix(field, "_id") || strings.HasSuffix(field, "_ids") || strings.HasSuffix(field, "Id") || strings.HasSuffix(field, "Ids")
}

func mapList(value string, transform func(string) (string, error)) (string, error) {
	parts := strings.Split(value, ",")
	for i, part := range parts {
		converted, err := transform(part)
		if err != nil {
			return "", err
		}
		parts[i] = converted
	}
	return strings.Join(parts, ","), nil
}

func mapURLPath(target *url.URL, transform func(string) (string, error)) error {
	parts := strings.Split(target.EscapedPath(), "/")
	changed := false
	for i, escaped := range parts {
		part, err := url.PathUnescape(escaped)
		if err != nil {
			return err
		}
		value, err := transform(part)
		if err != nil {
			return err
		}
		if value != part {
			parts[i] = url.PathEscape(value)
			changed = true
		}
	}
	if changed {
		target.RawPath = strings.Join(parts, "/")
		target.Path, _ = url.PathUnescape(target.RawPath)
	}
	return nil
}

func (c *Codec) externalLink(value string) string {
	if !strings.HasPrefix(value, "/") || strings.HasPrefix(value, "//") {
		return value
	}
	target, err := url.Parse(value)
	if err != nil {
		return value
	}
	originalPath := target.Path
	external := func(part string) (string, error) { return c.externalID(part), nil }
	_ = mapURLPath(target, external)
	query := target.Query()
	originalQuery := query.Encode()
	for field, values := range query {
		if referenceField(field) {
			for i, part := range values {
				values[i], _ = mapList(part, external)
			}
		}
	}
	if target.Path != originalPath || query.Encode() != originalQuery {
		target.RawQuery = query.Encode()
		return target.String()
	}
	return value
}

func isJSON(value string) bool {
	mediaType, _, err := mime.ParseMediaType(value)
	return err == nil && (mediaType == "application/json" || strings.HasSuffix(mediaType, "+json"))
}

func mapJSON(payload []byte, prepare func(any) (any, bool, error), translate func(string, string) (string, error)) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.UseNumber()
	var data any
	if err := decoder.Decode(&data); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errPublicReference
	}
	data, preparedChanged, err := prepare(data)
	if err != nil {
		return nil, err
	}
	mapped, mappedChanged, err := mapValue("", data, translate)
	if err != nil {
		return nil, err
	}
	if !preparedChanged && !mappedChanged {
		return payload, nil
	}
	return json.Marshal(mapped)
}

func mapValue(field string, value any, translate func(string, string) (string, error)) (any, bool, error) {
	switch value := value.(type) {
	case string:
		out, err := translate(field, value)
		return out, err == nil && out != value, err
	case []any:
		changed := false
		for i, child := range value {
			mapped, childChanged, err := mapValue(field, child, translate)
			if err != nil {
				return nil, false, err
			}
			if childChanged {
				changed = true
			}
			value[i] = mapped
		}
		return value, changed, nil
	case map[string]any:
		changed := false
		mapped := make(map[string]any, len(value))
		for key, child := range value {
			newKey, err := translate("ids", key)
			if err != nil {
				return nil, false, err
			}
			if newKey != key {
				changed = true
			}
			converted, childChanged, err := mapValue(key, child, translate)
			if err != nil {
				return nil, false, err
			}
			if childChanged {
				changed = true
			}
			mapped[newKey] = converted
		}
		return mapped, changed, nil
	}
	return value, false, nil
}

type publicResponse struct {
	http.ResponseWriter
	content         *Codec
	scope           string
	req             *http.Request
	ctx             context.Context
	body            bytes.Buffer
	status          int
	json            bool
	failed          bool
	mu              sync.Mutex
	transformedTags map[string]struct{}
}

func (w *publicResponse) recordTransformedETag(tag string) {
	w.mu.Lock()
	if w.transformedTags == nil {
		w.transformedTags = make(map[string]struct{}, 2)
	}
	w.transformedTags[tag] = struct{}{}
	w.mu.Unlock()
}

func (w *publicResponse) isTransformedETag(tag string) bool {
	if tag == "" {
		return false
	}
	w.mu.Lock()
	_, ok := w.transformedTags[tag]
	w.mu.Unlock()
	return ok
}

func isPublicCacheControl(header string) bool {
	for _, directive := range strings.Split(header, ",") {
		if strings.EqualFold(strings.TrimSpace(directive), "public") {
			return true
		}
	}
	return false
}

func (w *publicResponse) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *publicResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	if status == http.StatusNotModified {
		upstreamETag := w.Header().Get("ETag")
		if w.isTransformedETag(upstreamETag) {
			w.ResponseWriter.WriteHeader(http.StatusNotModified)
			return
		}
		ct := w.Header().Get("Content-Type")
		if (ct == "" || isJSON(ct)) && strings.HasPrefix(upstreamETag, `"v1:`) && !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			public := isPublicCacheControl(w.Header().Get("Cache-Control"))
			w.Header().Del("Content-Length")
			w.Header().Del("ETag")
			wildReq := w.req.Clone(w.ctx)
			wildReq.Header.Set("If-None-Match", "*")
			transport.RespondConditionalBytes(w.ResponseWriter, wildReq, "publicids:"+w.scope, public, transport.EncodedPayload{
				ETagRevision: w.content.etagRevision(w.scope, upstreamETag),
				RawJSON:      []byte("{}"),
			})
			return
		}
	}
	w.json = isJSON(w.Header().Get("Content-Type"))
	if !w.json {
		if err := w.linkHeaders(); err != nil {
			w.failed = true
			w.Header().Del("Content-Length")
			w.Header().Del("Location")
			w.Header().Del("Content-Location")
			w.Header().Del("ETag")
			httpError(w.ResponseWriter, w.req, http.StatusServiceUnavailable, "unavailable")
			return
		}
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *publicResponse) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.failed {
		return 0, io.ErrShortWrite
	}
	if !w.json {
		return w.ResponseWriter.Write(data)
	}
	if w.body.Len()+len(data) > maxJSONResponse {
		w.failed = true
		return 0, io.ErrShortWrite
	}
	return w.body.Write(data)
}

func (w *publicResponse) linkHeaders() error {
	var refs []string
	collect := func(value string) (string, error) {
		refs = append(refs, value)
		return value, nil
	}
	names := []string{"Location", "Content-Location"}
	for _, name := range names {
		if value := w.Header().Get(name); value != "" {
			_, _ = mapIssuedLink(value, collect)
		}
	}
	translate, err := w.content.issuedTransform(w.ctx, refs, false)
	if err != nil {
		return err
	}
	for _, name := range names {
		if value := w.Header().Get(name); value != "" {
			mapped, err := mapIssuedLink(value, translate)
			if err != nil {
				return err
			}
			w.Header().Set(name, w.content.externalLink(mapped))
		}
	}
	return nil
}

func (w *publicResponse) finish() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if !w.json {
		return
	}
	payload := w.body.Bytes()
	var err error
	if len(payload) > 0 && !w.failed {
		payload, err = mapJSON(payload, func(data any) (any, bool, error) {
			return w.content.jsonIssued(w.ctx, w.scope, data, false)
		}, func(field, value string) (string, error) {
			switch field {
			case "next", "next_cursor", "nextCursor":
				if w.scope != "/api/v1/catalog/me/enrollments" {
					return w.content.externalCursor(w.scope, value), nil
				}
			}
			return w.content.externalLink(w.content.externalID(value)), nil
		})
	}
	if err == nil && !w.failed {
		err = w.linkHeaders()
	}
	if w.failed || err != nil {
		w.Header().Del("Content-Length")
		w.Header().Del("Location")
		w.Header().Del("Content-Location")
		w.Header().Del("ETag")
		httpError(w.ResponseWriter, w.req, http.StatusServiceUnavailable, "unavailable")
		return
	}
	upstreamETag := w.Header().Get("ETag")
	cacheable := w.status == http.StatusOK && upstreamETag != "" && !strings.Contains(w.Header().Get("Cache-Control"), "no-store")
	if cacheable {
		if w.isTransformedETag(upstreamETag) {
			if len(payload) > 0 {
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			}
			w.ResponseWriter.WriteHeader(w.status)
			if len(payload) > 0 && w.req.Method != http.MethodHead {
				_, _ = w.ResponseWriter.Write(payload)
			}
			return
		}
		public := isPublicCacheControl(w.Header().Get("Cache-Control"))
		w.Header().Del("Content-Length")
		w.Header().Del("ETag")
		raw := payload
		if len(raw) == 0 && w.req.Method == http.MethodHead {
			raw = []byte("{}")
		}
		transport.RespondConditionalBytes(w.ResponseWriter, w.req, "publicids:"+w.scope, public, transport.EncodedPayload{
			ETagRevision: w.content.etagRevision(w.scope, upstreamETag),
			RawJSON:      raw,
		})
		return
	}
	if len(payload) > 0 {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.Header().Del("ETag")
	}
	w.ResponseWriter.WriteHeader(w.status)
	if len(payload) > 0 && w.req.Method != http.MethodHead {
		_, _ = w.ResponseWriter.Write(payload)
	}
}

func httpError(w http.ResponseWriter, r *http.Request, status int, code string) {
	transport.WriteProblemJSON(w, r, status, map[string]string{"code": code})
}
