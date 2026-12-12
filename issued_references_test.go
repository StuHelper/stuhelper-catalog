package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/postgres"
	"github.com/StuHelper/stuhelper-catalog/publicids"
)

func TestIssuedCatalogReferencesProtectManualImportsAndExistingObjects(t *testing.T) {
	ctx := t.Context()
	repo, migration := database(t)
	service := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	admin := c.Principal{Subject: "issuer:source-operator", Schools: []string{"school"}, CanImport: true}
	reader := c.Principal{Subject: "issuer:student"}
	if _, err := migration.Exec(context.Background(), `DROP TRIGGER IF EXISTS issue_public_object_reference ON catalog.objects; ALTER TABLE catalog.objects DROP COLUMN IF EXISTS public_reference; DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Import(ctx, admin, "original-import", c.Import{SchoolID: "school", SourceID: "manual-sheet", Revision: 1, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "school", SchoolID: "school", Kind: "school", Name: "Test School"},
		{ID: "department-1", SchoolID: "school", Kind: "department", Name: "Test Department"},
		{ID: "course-1", SchoolID: "school", Kind: "course", Name: "Older Course", Code: "CS101", DepartmentID: "department-1"},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, migration); err != nil {
		t.Fatal(err)
	}
	if err := repo.CheckIssuedReferences(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Pool.Exec(context.Background(), `UPDATE catalog.objects SET public_reference=gen_random_uuid() WHERE id='course-1'`); err == nil {
		t.Fatal("the Catalog runtime role may overwrite public IDs")
	}
	codec, err := publicids.New(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	codec = codec.WithIssuedReferences(repo)
	catalog := httpapi.Handler{Service: service, Authenticate: func(r *http.Request) (c.Principal, error) {
		if r.Method == http.MethodPost {
			return admin, nil
		}
		return reader, nil
	}}.Routes()
	modules := http.NewServeMux()
	modules.Handle("/api/v1/catalog/", catalog)
	modules.HandleFunc("GET /api/v1/resources", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("course_id") != "course-1" {
			t.Errorf("resource provider received %q", r.URL.Query().Get("course_id"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{
			"id": "course-1", "title": "course-1", "associations": map[string]any{"course_id": "course-1"},
		}}})
	})
	handler := codec.Middleware(modules)
	request := func(t *testing.T, method, path, payload string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(payload))
		if payload != "" {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Idempotency-Key", "manual-import-2")
		}
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, r)
		if reply.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, reply.Code, status, reply.Body.String())
		}
		return reply
	}
	in := c.Import{SchoolID: "school", SourceID: "manual-sheet", Revision: 2, FetchedAt: time.Now(), Objects: []c.Object{
		{ID: "course-2", SchoolID: "school", Kind: "course", Name: "Newer Course", Code: "CS102", DepartmentID: "department-1"},
		{ID: "buaa:course:6dd09ca78fd4affd9b9357dd36d28d40", SchoolID: "school", Kind: "course", Name: "Managed Course", Code: "CS103"},
	}}
	payload, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	request(t, http.MethodPost, "/api/v1/catalog/imports", string(payload), http.StatusOK)
	out := request(t, http.MethodGet, "/api/v1/catalog/objects?kind=course", "", http.StatusOK)
	var page c.Page
	if err := json.Unmarshal(out.Body.Bytes(), &page); err != nil || len(page.Items) != 3 {
		t.Fatalf("course list = %+v, %v", page, err)
	}
	objects := make(map[string]c.Object)
	for _, item := range page.Items {
		objects[item.Code] = item
	}
	older, newer := objects["CS101"], objects["CS102"]
	pattern := regexp.MustCompile(`^cat-ref-v1:[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	if !pattern.MatchString(older.ID) || !pattern.MatchString(newer.ID) || older.ID == newer.ID || !pattern.MatchString(older.DepartmentID) || older.DepartmentID != newer.DepartmentID || !strings.HasPrefix(objects["CS103"].ID, "cat-v1:") {
		t.Fatalf("published references did not separate business codes from IDs: %+v", objects)
	}
	request(t, http.MethodGet, "/api/v1/catalog/objects/course-1", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/catalog/objects/course-2", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/catalog/objects/unknown-source-reference", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/catalog/objects/school", "", http.StatusOK)
	request(t, http.MethodGet, "/api/v1/catalog/o%62jects/course-1", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/catalog/objects/lookup?ids=course-1", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/resources?course_id=course-1", "", http.StatusBadRequest)
	request(t, http.MethodGet, "/api/v1/resources?course_id=unknown-source-reference", "", http.StatusBadRequest)
	detail := request(t, http.MethodGet, "/api/v1/catalog/objects/"+url.PathEscape(older.ID), "", http.StatusOK)
	var object c.Object
	if err := json.Unmarshal(detail.Body.Bytes(), &object); err != nil || object.ID != older.ID || object.Code != "CS101" {
		t.Fatalf("resolved detail = %+v, %v", object, err)
	}
	cross := request(t, http.MethodGet, "/api/v1/resources?course_id="+url.QueryEscape(older.ID), "", http.StatusOK).Body.String()
	if !strings.Contains(cross, `"id":"course-1"`) || !strings.Contains(cross, `"title":"course-1"`) || !strings.Contains(cross, `"course_id":"`+older.ID+`"`) {
		t.Fatalf("typed association and independent resource record disagree: %s", cross)
	}
	t.Run("resource categories are local even when another catalog object has the same id", func(t *testing.T) {
		modules.HandleFunc("POST /api/v1/resources", func(w http.ResponseWriter, r *http.Request) {
			var body struct {
				Metadata struct {
					CategoryID   string `json:"category_id"`
					Associations struct {
						CourseID string `json:"course_id"`
					} `json:"associations"`
				} `json:"metadata"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Metadata.CategoryID != "course-2" || body.Metadata.Associations.CourseID != "course-1" {
				t.Errorf("wrong metadata: %+v", body.Metadata)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(body)
		})
		body := `{"metadata":{"category_id":"course-2","associations":{"course_id":"` + older.ID + `"}}}`
		got := request(t, http.MethodPost, "/api/v1/resources", body, http.StatusOK)
		if !strings.Contains(got.Body.String(), `"category_id":"course-2"`) || !strings.Contains(got.Body.String(), older.ID) {
			t.Fatalf("resource response: %s", got.Body)
		}
		request(t, http.MethodGet, "/api/v1/resources?category_id=notes&course_id="+url.QueryEscape(older.ID), "", http.StatusOK)
	})
	t.Run("favorite target lists preserve item boundaries and convert only academic targets", func(t *testing.T) {
		modules.HandleFunc("GET /api/v1/favorites/items", func(w http.ResponseWriter, r *http.Request) {
			expected := "target_ids=course-1,course-2"
			if r.URL.Query().Get("kind") == "resource" {
				expected = "target_ids=a,b%2Cc,d%2Ccat-v1%3Abad"
			}
			if !strings.Contains(r.URL.RawQuery, expected) {
				t.Errorf("received %q, want %q", r.URL.RawQuery, expected)
			}
			w.WriteHeader(http.StatusOK)
		})
		request(t, http.MethodGet, "/api/v1/favorites/items?kind=course&target_ids="+url.QueryEscape(older.ID)+","+url.QueryEscape(newer.ID), "", http.StatusOK)
		request(t, http.MethodGet, "/api/v1/favorites/items?kind=resource&target_ids=a,b%2Cc,d%2Ccat-v1%3Abad", "", http.StatusOK)
	})
	if err := postgres.Migrate(ctx, migration); err != nil {
		t.Fatal(err)
	}
	repeat := request(t, http.MethodGet, "/api/v1/catalog/objects/"+url.PathEscape(older.ID), "", http.StatusOK)
	if err := json.Unmarshal(repeat.Body.Bytes(), &object); err != nil || object.ID != older.ID {
		t.Fatalf("re-running migration changed the issued ID: %+v, %v", object, err)
	}
}

func TestReviewComposerCandidatesRoundTripIssuedReferences(t *testing.T) {
	repo, _ := database(t)
	service := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	admin := c.Principal{Subject: "fixture-admin", Schools: []string{"school"}, CanImport: true}
	_, err := service.Import(t.Context(), admin, "candidate-import", c.Import{
		SchoolID: "school", SourceID: "fixture", Revision: 1, FetchedAt: time.Now(), Objects: []c.Object{
			{ID: "school", Kind: "school", SchoolID: "school", Name: "School"},
			{ID: "autumn", Kind: "term", SchoolID: "school", Name: "Autumn"},
			{ID: "instructor", Kind: "teacher", SchoolID: "school", Name: "Instructor"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	codec, err := publicids.New(bytes.Repeat([]byte{5}, 32))
	if err != nil {
		t.Fatal(err)
	}
	type candidate struct {
		ID string `json:"id"`
	}
	var choices struct {
		Terms    []candidate `json:"terms"`
		Teachers []candidate `json:"teachers"`
		Draft    string      `json:"own_draft_id"`
	}
	handler := codec.WithIssuedReferences(repo).Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"terms":[{"id":"autumn"}],"teachers":[{"id":"instructor"}],"own_draft_id":"autumn"}`))
			return
		}
		if r.URL.Query().Get("term_id") != "autumn" || r.URL.Query().Get("teacher_id") != "instructor" {
			t.Error("selected term or teacher did not return to its original object")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	const path = "/api/v1/reviews/compose"
	first := httptest.NewRecorder()
	handler.ServeHTTP(first, httptest.NewRequest(http.MethodGet, path, nil))
	if err := json.Unmarshal(first.Body.Bytes(), &choices); err != nil || len(choices.Terms) != 1 || len(choices.Teachers) != 1 || choices.Draft != "autumn" {
		t.Fatalf("unexpected composer response: %s", first.Body)
	}
	q := url.Values{"term_id": {choices.Terms[0].ID}, "teacher_id": {choices.Teachers[0].ID}}
	second := httptest.NewRecorder()
	handler.ServeHTTP(second, httptest.NewRequest(http.MethodGet, path+"?"+q.Encode(), nil))
	if second.Code != http.StatusNoContent {
		t.Fatalf("composer choices cannot be reused: %d %s", second.Code, first.Body)
	}
}
