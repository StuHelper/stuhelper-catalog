package publicids_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/StuHelper/stuhelper-catalog/publicids"
	"github.com/StuHelper/stuhelper-platform/transport"
)

func TestCatalogIdentifiersRemainStableAcrossBusinessRoutes(t *testing.T) {
	codec, err := publicids.New(bytes.Repeat([]byte{5}, 32))
	if err != nil {
		t.Fatal(err)
	}
	internal := "buaa:course:6dd09ca78fd4affd9b9357dd36d28d40"
	teacher := "buaa:teacher:39135ab6b0c4e13efbcb0a532ef3ac0c"
	storage := "sports:offering:fd7242c14378cb292ada92cf99dd1971"
	oldCursor := base64.RawURLEncoding.EncodeToString([]byte(internal))
	activityID := "course/" + oldCursor + "/2026-12-04"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects", nil)
	businessRoute := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Location", "/api/v1/catalog/objects/"+teacher+"/photos/file")
		if err := json.NewEncoder(w).Encode(map[string]any{
			"next":      oldCursor,
			"items":     []any{map[string]any{"id": internal, "teacher_ids": []string{teacher}, "id_stays_exact": "a-user-submitted-text", "offering_id": storage, "code": "C101"}},
			"course_id": internal, "avatar_url": "/api/v1/catalog/objects/" + teacher + "/photos/file",
			"links":       map[string]string{teacher: internal},
			"activity_id": activityID, "record_id": "catalog:" + internal,
		}); err != nil {
			t.Error(err)
		}
	}))
	out := httptest.NewRecorder()
	businessRoute.ServeHTTP(out, req)
	if out.Code != 200 || strings.Contains(out.Body.String(), internal) || strings.Contains(out.Body.String(), teacher) || strings.Contains(out.Body.String(), storage) || strings.Contains(out.Body.String(), oldCursor) || strings.Contains(out.Header().Get("Location"), teacher) {
		t.Fatalf("a catalog identifier or raw cursor escaped a response: %d %s", out.Code, out.Body.String())
	}
	var result struct {
		Next       string            `json:"next"`
		CourseID   string            `json:"course_id"`
		AvatarURL  string            `json:"avatar_url"`
		Links      map[string]string `json:"links"`
		ActivityID string            `json:"activity_id"`
		RecordID   string            `json:"record_id"`
		Items      []struct {
			ID       string   `json:"id"`
			Teachers []string `json:"teacher_ids"`
			Offering string   `json:"offering_id"`
			Code     string   `json:"code"`
		} `json:"items"`
	}
	if err = json.Unmarshal(out.Body.Bytes(), &result); err != nil || len(result.Items) != 1 {
		t.Fatalf("response shape: %+v %v", result, err)
	}
	item := result.Items[0]
	if len(item.Teachers) != 1 || item.ID != result.CourseID || item.Code != "C101" || result.AvatarURL != out.Header().Get("Location") || result.Links[item.Teachers[0]] != item.ID {
		t.Fatalf("response references disagree: %+v", result)
	}
	if result.RecordID != "catalog:"+item.ID || result.ActivityID != "course/"+base64.RawURLEncoding.EncodeToString([]byte(item.ID))+"/2026-12-04" {
		t.Fatalf("compound references disagree: %+v", result)
	}
	crossModule := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/reviews/"+internal || r.URL.Query().Get("teacher_id") != teacher {
			t.Errorf("related module received unusable references: %s", r.URL)
		}
		var in struct {
			OfferingID string `json:"offering_id"`
			Body       string `json:"body"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.OfferingID != storage || in.Body != "ordinary prose" {
			t.Errorf("related module received unusable body: %+v, %v", in, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	write := httptest.NewRequest(http.MethodPost, "/api/v1/reviews/"+item.ID+"?teacher_id="+url.QueryEscape(item.Teachers[0]), strings.NewReader(`{"offering_id":"`+item.Offering+`","body":"ordinary prose"}`))
	write.Header.Set("Content-Type", "application/json")
	out = httptest.NewRecorder()
	crossModule.ServeHTTP(out, write)
	if out.Code != http.StatusNoContent {
		t.Fatalf("public ID round trip failed: %d", out.Code)
	}
	readPage := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") != oldCursor {
			t.Errorf("next cursor did not round trip: %s", r.URL)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	out = httptest.NewRecorder()
	readPage.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?after="+url.QueryEscape(result.Next), nil))
	if out.Code != http.StatusNoContent {
		t.Fatalf("cursor round trip failed: %d", out.Code)
	}
	out = httptest.NewRecorder()
	readPage.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/v1/catalog/directory?after="+url.QueryEscape(result.Next), nil))
	if out.Code != http.StatusBadRequest {
		t.Fatalf("a cursor from a different route was accepted: %d", out.Code)
	}
	out = httptest.NewRecorder()
	readPage.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?after="+url.QueryEscape(oldCursor), nil))
	if out.Code != http.StatusBadRequest {
		t.Fatalf("the old cursor was accepted: %d", out.Code)
	}
}

func TestCatalogIdentifierBoundaryRejectsRawLookupAndPreservesFileStreaming(t *testing.T) {
	codec, err := publicids.New(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	known := "buaa:course:6dd09ca78fd4affd9b9357dd36d28d40"
	called := 0
	handler := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called++
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", "44")
		w.Write([]byte(known))
	}))
	for _, target := range []string{
		"/api/v1/catalog/objects/" + known,
		"/api/v1/resources?course_id=" + url.QueryEscape(known),
		"/api/v1/catalog/directory?department_ids=" + url.QueryEscape("other,"+known),
	} {
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, target, nil))
		if out.Code != http.StatusBadRequest || called != 0 {
			t.Errorf("raw identifier was routed: %d %d", out.Code, called)
		}
	}
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/v1/resources/resource-id/download", nil))
	if called != 1 || out.Code != http.StatusOK || out.Body.String() != known || out.Header().Get("Content-Length") != "44" {
		t.Fatalf("file response was altered: %d %d %s", called, out.Code, out.Body.String())
	}
}

func TestMiddlewareShortCircuitsConditional304AndPreservesProsePrefix(t *testing.T) {
	codec, err := publicids.New(bytes.Repeat([]byte{9}, 32))
	if err != nil {
		t.Fatal(err)
	}
	internal := "buaa:course:6dd09ca78fd4affd9b9357dd36d28d40"
	var loads int
	readHandler := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := transport.RespondConditionalRevision(w, r, "catalog:list", "rev-7", false, func() (any, error) {
			loads++
			return map[string]any{"id": internal}, nil
		}); err != nil {
			t.Error(err)
		}
	}))
	first := httptest.NewRecorder()
	readHandler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects", nil))
	publicTag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || loads != 1 || publicTag == "" || strings.Contains(first.Body.String(), internal) {
		t.Fatalf("first read failed: code=%d loads=%d tag=%q body=%s", first.Code, loads, publicTag, first.Body.String())
	}
	var firstObj struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &firstObj); err != nil || !strings.HasPrefix(firstObj.ID, "cat-v1:") {
		t.Fatalf("expected public ID in response, got %s (%v)", first.Body.String(), err)
	}

	// Matching public ETag must short-circuit 304 without calling loadBody.
	hitReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects", nil)
	hitReq.Header.Set("If-None-Match", publicTag)
	hit := httptest.NewRecorder()
	readHandler.ServeHTTP(hit, hitReq)
	if hit.Code != http.StatusNotModified || loads != 1 || hit.Header().Get("ETag") != publicTag || hit.Body.Len() != 0 {
		t.Fatalf("304 did not short-circuit: code=%d loads=%d tag=%q body=%q", hit.Code, loads, hit.Header().Get("ETag"), hit.Body.String())
	}

	// Internal upstream ETag must NOT match across the publicids boundary.
	internalTag := transport.FormatConditionalETag("catalog:list", "rev-7")
	rawReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects", nil)
	rawReq.Header.Set("If-None-Match", internalTag)
	rawResp := httptest.NewRecorder()
	readHandler.ServeHTTP(rawResp, rawReq)
	if rawResp.Code != http.StatusOK || loads != 2 {
		t.Fatalf("internal ETag unexpectedly matched: code=%d loads=%d", rawResp.Code, loads)
	}

	// Free-text fields starting with "cat-v1:" must neither 400 nor silently decode into internal IDs.
	var received struct {
		CourseID string `json:"course_id"`
		Body     string `json:"body"`
		Title    string `json:"title"`
	}
	writeHandler := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode failed: %v", err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	payload := `{"course_id":"` + firstObj.ID + `","body":"cat-v1:not-an-id prose","title":"` + firstObj.ID + `"}`
	writeReq := httptest.NewRequest(http.MethodPost, "/api/v1/reviews", strings.NewReader(payload))
	writeReq.Header.Set("Content-Type", "application/json")
	writeResp := httptest.NewRecorder()
	writeHandler.ServeHTTP(writeResp, writeReq)
	if writeResp.Code != http.StatusNoContent {
		t.Fatalf("free-text cat-v1 prefix rejected: code=%d body=%s", writeResp.Code, writeResp.Body.String())
	}
	if received.CourseID != internal || received.Body != "cat-v1:not-an-id prose" || received.Title != firstObj.ID {
		t.Fatalf("unexpected field translation: %+v", received)
	}
}
