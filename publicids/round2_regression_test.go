package publicids

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMiddlewarePreservesUnchangedJSONRawArrayCursorsAndNonJSON304(t *testing.T) {
	codec, err := New(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	t.Run("unchanged JSON request preserves exact bytes", func(t *testing.T) {
		raw := []byte(`{"z_field":"<ok>&1","a_field":42}`)
		var seen []byte
		mw := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var readErr error
			seen, readErr = io.ReadAll(r.Body)
			if readErr != nil {
				t.Errorf("read body: %v", readErr)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		}))
		req := httptest.NewRequest(http.MethodPost, "/api/v1/billing/payments/callback", bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if !bytes.Equal(seen, raw) {
			t.Fatalf("unchanged JSON was re-encoded: got %q want %q", string(seen), string(raw))
		}
	})

	t.Run("non-wrapped after cursors pass through without 400", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/reviews/me/drafts?after=draft-raw-id-1",
			"/api/v1/reviews/me/votes?after=vote-public-code-1",
			"/api/v1/moderation/tasks?after=2026-12-11T00:00:00Z_task-1",
		} {
			var gotAfter string
			mw := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAfter = r.URL.Query().Get("after")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[]`))
			}))
			rec := httptest.NewRecorder()
			mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK || gotAfter == "" {
				t.Fatalf("%s: status=%d after=%q body=%s", path, rec.Code, gotAfter, rec.Body.String())
			}
		}
	})

	t.Run("non-JSON 304 keeps raw ETag", func(t *testing.T) {
		const rawETag = `"v1:avatar-raw-tag"`
		mw := codec.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/png")
			w.Header().Set("Cache-Control", "public, no-cache")
			w.Header().Set("ETag", rawETag)
			w.WriteHeader(http.StatusNotModified)
		}))
		rec := httptest.NewRecorder()
		mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/profiles/abc/avatar", nil))
		if rec.Code != http.StatusNotModified || rec.Header().Get("ETag") != rawETag {
			t.Fatalf("status=%d etag=%q want %q", rec.Code, rec.Header().Get("ETag"), rawETag)
		}
	})

	t.Run("community linked_target catalog IDs qualify for issued reference translation", func(t *testing.T) {
		if !catalogReferenceField("/api/v1/community/posts", "id", "linked_target", map[string]any{"kind": "course"}) {
			t.Fatal("expected community linked_target course id to qualify")
		}
		if !catalogReferenceField("/api/v1/community/posts/p-1", "id", "linked_target", map[string]any{"kind": "teacher"}) {
			t.Fatal("expected community linked_target teacher id to qualify")
		}
		if catalogReferenceField("/api/v1/community/posts", "id", "linked_target", map[string]any{"kind": "boya_course"}) {
			t.Fatal("boya_course linked_target id must not be treated as a catalog ID")
		}
	})
}
