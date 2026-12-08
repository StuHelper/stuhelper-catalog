package catalog_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	catalog "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/httpapi"
	"github.com/StuHelper/stuhelper-catalog/publicids"
	"github.com/StuHelper/stuhelper-platform/policy"
)

type stubPolicyRepo struct {
	policy.Repository
	values map[policy.Target]json.RawMessage
	err    error
}

func (r *stubPolicyRepo) Effective(_ context.Context, target policy.Target) (policy.Persisted, error) {
	if r.err != nil {
		return policy.Persisted{}, r.err
	}
	if v, ok := r.values[target]; ok {
		return policy.Persisted{Target: target, Revision: policy.Revision{Revision: 1, Value: v}}, nil
	}
	if target.SchoolID != "" {
		global := policy.Target{Key: target.Key}
		if v, ok := r.values[global]; ok {
			return policy.Persisted{Target: global, Revision: policy.Revision{Revision: 1, Value: v}}, nil
		}
	}
	return policy.Persisted{}, policy.ErrNotFound
}

func TestCatalogPolicyDescriptorsAndDynamicCutoffs(t *testing.T) {
	reg := policy.NewRegistry()
	for _, d := range catalog.PolicyDescriptors() {
		if err := reg.Register(d); err != nil {
			t.Fatalf("register %s: %v", d.Key, err)
		}
	}
	// Write-time Enum descriptor constrains allowed term labels before persistence.
	desc, ok := reg.Lookup(catalog.PolicyPlatformStartTermOrderKey)
	if !ok || desc.ValueType != policy.Enum {
		t.Fatalf("expected Enum descriptor for %s, got %+v", catalog.PolicyPlatformStartTermOrderKey, desc)
	}
	for _, bad := range []string{"invalid-term", "2023-fall", "20233", ""} {
		if slices.Contains(desc.EnumValues, bad) {
			t.Fatalf("EnumValues should not contain invalid label %q", bad)
		}
	}
	if !slices.Contains(desc.EnumValues, "2024-spring") {
		t.Fatalf("EnumValues missing 2024-spring")
	}
	repo := &stubPolicyRepo{values: map[policy.Target]json.RawMessage{}}
	store := policy.NewStore(reg, repo, time.Minute)
	if _, err := store.Update(t.Context(), policy.Change{
		Target:         policy.Target{Key: catalog.PolicyPlatformStartTermOrderKey, SchoolID: "buaa"},
		Actor:          "admin",
		IdempotencyKey: "bad-term-1",
		Reason:         "bad term test",
	}, json.RawMessage(`"2023-fall"`)); !errors.Is(err, policy.ErrInvalid) {
		t.Fatalf("store.Update(2023-fall) = %v, want ErrInvalid", err)
	}
	svc := &catalog.Service{Policies: store}

	year, season, orderKey, err := svc.StartTermCutoff(t.Context(), "buaa")
	if err != nil || year != 2023 || season != "autumn" || orderKey != catalog.TermOrderKey(2023, "autumn") {
		t.Fatalf("default cutoff: %d %s %d err=%v", year, season, orderKey, err)
	}
	interval, err := svc.SyncInterval(t.Context(), "buaa")
	if err != nil || interval != 86400*time.Second {
		t.Fatalf("default sync interval: %v err=%v", interval, err)
	}

	// School override takes effect after cache invalidation.
	repo.values[policy.Target{Key: catalog.PolicyPlatformStartTermOrderKey, SchoolID: "buaa"}] = json.RawMessage(`"2024-spring"`)
	repo.values[policy.Target{Key: catalog.PolicySyncIntervalSeconds, SchoolID: "buaa"}] = json.RawMessage(`3600`)
	store.Invalidate("")

	year, season, orderKey, err = svc.StartTermCutoff(t.Context(), "buaa")
	if err != nil || year != 2024 || season != "spring" || orderKey != catalog.TermOrderKey(2024, "spring") {
		t.Fatalf("overridden cutoff: %d %s %d err=%v", year, season, orderKey, err)
	}
	interval, err = svc.SyncInterval(t.Context(), "buaa")
	if err != nil || interval != time.Hour {
		t.Fatalf("overridden sync interval: %v err=%v", interval, err)
	}

	// Other schools still inherit default.
	year, season, _, err = svc.StartTermCutoff(t.Context(), "other")
	if err != nil || year != 2023 || season != "autumn" {
		t.Fatalf("other school cutoff: %d %s err=%v", year, season, err)
	}

	// Invalid term label or store outage fails closed.
	repo.values[policy.Target{Key: catalog.PolicyPlatformStartTermOrderKey, SchoolID: "buaa"}] = json.RawMessage(`"invalid-term"`)
	store.Invalidate("")
	if _, _, _, err := svc.StartTermCutoff(t.Context(), "buaa"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on invalid label, got %v", err)
	}
	repo.err = errors.New("db down")
	store.Invalidate("")
	if _, err := svc.SyncInterval(t.Context(), "buaa"); !errors.Is(err, catalog.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable on outage, got %v", err)
	}
}

type toggleReadAccess struct {
	school  string
	revoked bool
}

func (a *toggleReadAccess) Scope(context.Context, catalog.Principal, string) (string, error) {
	if a.revoked {
		return "", catalog.ErrForbidden
	}
	return a.school, nil
}

func TestCatalogConditionalETagChecksLiveAuthFirst(t *testing.T) {
	svc, adminPrincipal, input := fixture(t)
	if _, err := svc.Import(t.Context(), adminPrincipal, "seed-etag-1", input); err != nil {
		t.Fatal(err)
	}
	access := &toggleReadAccess{school: "school"}
	svc.ReadAccess = access
	reader := catalog.Principal{Subject: "student-1", Schools: []string{"school"}}
	router := (httpapi.Handler{
		Service: svc,
		Authenticate: func(*http.Request) (catalog.Principal, error) {
			return reader, nil
		},
	}).Routes()

	get := func(path, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		return w
	}

	first := get("/api/v1/catalog/objects/course", "")
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || tag == "" || first.Header().Get("Cache-Control") != "private, no-cache" || first.Header().Get("Vary") == "" {
		t.Fatalf("first read: code=%d header=%v body=%s", first.Code, first.Header(), first.Body.String())
	}
	second := get("/api/v1/catalog/objects/course", tag)
	if second.Code != http.StatusNotModified || second.Body.Len() != 0 || second.Header().Get("ETag") != tag {
		t.Fatalf("conditional 304: code=%d header=%v body=%s", second.Code, second.Header(), second.Body.String())
	}

	// Revoking access must return 403 no-store even with matching ETag or wildcard.
	access.revoked = true
	for _, inm := range []string{tag, "*"} {
		denied := get("/api/v1/catalog/objects/course", inm)
		if denied.Code != http.StatusForbidden || denied.Header().Get("Cache-Control") != "no-store" || denied.Header().Get("ETag") != "" {
			t.Fatalf("revoked read (%s): code=%d header=%v", inm, denied.Code, denied.Header())
		}
	}

	// Verify publicids middleware preserves strong ETag and 304 revalidation, including paginated next cursors.
	access.revoked = false
	codec, err := publicids.New(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	gateway := codec.Middleware(router)
	gwGet := func(path, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		w := httptest.NewRecorder()
		gateway.ServeHTTP(w, req)
		return w
	}
	// Seed a second course so limit=1 produces a paginated next cursor.
	extra := input
	extra.Objects = []catalog.Object{{ID: "course-2", Kind: "course", SchoolID: "school", Name: "Course Two", DepartmentID: "dept"}}
	if _, err := svc.Import(t.Context(), adminPrincipal, "seed-etag-2", extra); err != nil {
		t.Fatal(err)
	}
	gwFirst := gwGet("/api/v1/catalog/objects?kind=course&limit=1", "")
	gwTag := gwFirst.Header().Get("ETag")
	if gwFirst.Code != http.StatusOK || gwTag == "" || gwFirst.Header().Get("Cache-Control") != "private, no-cache" {
		t.Fatalf("gateway first read: code=%d header=%v body=%s", gwFirst.Code, gwFirst.Header(), gwFirst.Body.String())
	}
	gwSecond := gwGet("/api/v1/catalog/objects?kind=course&limit=1", gwTag)
	if gwSecond.Code != http.StatusNotModified || gwSecond.Body.Len() != 0 || gwSecond.Header().Get("ETag") != gwTag {
		t.Fatalf("gateway conditional 304: code=%d header=%v body=%s", gwSecond.Code, gwSecond.Header(), gwSecond.Body.String())
	}
	// HEAD through publicids must emit the exact same ETag as GET and honor If-None-Match.
	headReq := httptest.NewRequest(http.MethodHead, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	headRec := httptest.NewRecorder()
	gateway.ServeHTTP(headRec, headReq)
	if headRec.Code != http.StatusOK || headRec.Body.Len() != 0 || headRec.Header().Get("ETag") != gwTag {
		t.Fatalf("gateway HEAD without INM: code=%d body=%d etag=%q want=%q", headRec.Code, headRec.Body.Len(), headRec.Header().Get("ETag"), gwTag)
	}
	head304Req := httptest.NewRequest(http.MethodHead, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	head304Req.Header.Set("If-None-Match", gwTag)
	head304Rec := httptest.NewRecorder()
	gateway.ServeHTTP(head304Rec, head304Req)
	if head304Rec.Code != http.StatusNotModified || head304Rec.Body.Len() != 0 || head304Rec.Header().Get("ETag") != gwTag {
		t.Fatalf("gateway HEAD with INM: code=%d body=%d etag=%q want=%q", head304Rec.Code, head304Rec.Body.Len(), head304Rec.Header().Get("ETag"), gwTag)
	}
	// Wildcard If-None-Match: * through publicids must emit the exact same public ETag as GET/HEAD.
	wildReq := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	wildReq.Header.Set("If-None-Match", "*")
	wildRec := httptest.NewRecorder()
	gateway.ServeHTTP(wildRec, wildReq)
	if wildRec.Code != http.StatusNotModified || wildRec.Body.Len() != 0 || wildRec.Header().Get("ETag") != gwTag {
		t.Fatalf("gateway GET If-None-Match: *: code=%d body=%d etag=%q want=%q", wildRec.Code, wildRec.Body.Len(), wildRec.Header().Get("ETag"), gwTag)
	}
	// Multi-header If-None-Match with a stale raw internal ETag on a subsequent line must return full 200 JSON (never 200 null).
	rawDirect := get("/api/v1/catalog/objects?kind=course&limit=1", "")
	rawTag := rawDirect.Header().Get("ETag")
	multiMiss := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	multiMiss.Header.Add("If-None-Match", `"unrelated"`)
	multiMiss.Header.Add("If-None-Match", rawTag)
	multiMissRec := httptest.NewRecorder()
	gateway.ServeHTTP(multiMissRec, multiMiss)
	if multiMissRec.Code != http.StatusOK || multiMissRec.Header().Get("ETag") != gwTag || bytes.Equal(bytes.TrimSpace(multiMissRec.Body.Bytes()), []byte("null")) {
		t.Fatalf("multi-header internal ETag miss: code=%d etag=%q body=%s", multiMissRec.Code, multiMissRec.Header().Get("ETag"), multiMissRec.Body.String())
	}
	multiHit := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	multiHit.Header.Add("If-None-Match", `"unrelated"`)
	multiHit.Header.Add("If-None-Match", gwTag)
	multiHitRec := httptest.NewRecorder()
	gateway.ServeHTTP(multiHitRec, multiHit)
	if multiHitRec.Code != http.StatusNotModified || multiHitRec.Body.Len() != 0 || multiHitRec.Header().Get("ETag") != gwTag {
		t.Fatalf("multi-header public ETag hit: code=%d etag=%q body=%s", multiHitRec.Code, multiHitRec.Header().Get("ETag"), multiHitRec.Body.String())
	}
	// Quoted asterisk inside a valid ETag token must NOT be treated as wildcard '*'.
	quotedStar := httptest.NewRequest(http.MethodGet, "/api/v1/catalog/objects?kind=course&limit=1", nil)
	quotedStar.Header.Set("If-None-Match", `"not-a-wildcard,*,still-quoted"`)
	quotedStarRec := httptest.NewRecorder()
	gateway.ServeHTTP(quotedStarRec, quotedStar)
	if quotedStarRec.Code != http.StatusOK || quotedStarRec.Header().Get("ETag") != gwTag {
		t.Fatalf("quoted asterisk must not match wildcard: code=%d etag=%q body=%s", quotedStarRec.Code, quotedStarRec.Header().Get("ETag"), quotedStarRec.Body.String())
	}
	access.revoked = true
	gwDenied := gwGet("/api/v1/catalog/objects?kind=course&limit=1", gwTag)
	if gwDenied.Code != http.StatusForbidden || gwDenied.Header().Get("Cache-Control") != "no-store" || gwDenied.Header().Get("ETag") != "" {
		t.Fatalf("gateway revoked: code=%d header=%v", gwDenied.Code, gwDenied.Header())
	}
}

func TestCatalogDynamicStartTermInOfferingTermsAndProjection(t *testing.T) {
	svc, adminPrincipal, input := fixture(t)
	if _, err := svc.Import(t.Context(), adminPrincipal, "seed-cutoff-1", input); err != nil {
		t.Fatal(err)
	}
	reg := policy.NewRegistry()
	for _, d := range catalog.PolicyDescriptors() {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	repo := &stubPolicyRepo{values: map[policy.Target]json.RawMessage{
		{Key: catalog.PolicyPlatformStartTermOrderKey, SchoolID: "school"}: json.RawMessage(`"2027-spring"`),
	}}
	svc.Policies = policy.NewStore(reg, repo, time.Minute)

	terms, err := svc.CourseOfferingTerms(t.Context(), "course")
	if err != nil {
		t.Fatalf("CourseOfferingTerms: %v", err)
	}
	for _, term := range terms {
		if term.ID == "term1" {
			t.Fatalf("expected 2026-autumn (term1) filtered out by 2027-spring cutoff, got %+v", terms)
		}
	}
	if _, err := svc.CourseTermTeachers(t.Context(), "course", "term1"); !errors.Is(err, catalog.ErrInput) {
		t.Fatalf("expected ErrInput for pre-cutoff term1 teachers, got %v", err)
	}
	report, err := svc.RebuildDirectory(t.Context(), adminPrincipal, "school", nil)
	if err != nil {
		t.Fatalf("RebuildDirectory: %v", err)
	}
	if report.Policy.CutoffYear != 2027 || report.Policy.CutoffSeason != "spring" {
		t.Fatalf("projection rebuild did not pick up dynamic policy cutoff: %+v", report.Policy)
	}
	// SaveTermOrders triggers automatic rebuild and must preserve active school dynamic cutoff (2027-spring).
	if err := svc.SaveTermOrders(t.Context(), adminPrincipal, "school", []catalog.TermOrder{
		{ID: "term1", Year: 2026, Season: "autumn"},
		{ID: "term2", Year: 2027, Season: "spring"},
	}); err != nil {
		t.Fatalf("SaveTermOrders: %v", err)
	}
	afterTermSave, err := svc.DirectoryProjection(t.Context(), adminPrincipal, "school")
	if err != nil {
		t.Fatalf("DirectoryProjection after SaveTermOrders: %v", err)
	}
	if afterTermSave.Policy.CutoffYear != 2027 || afterTermSave.Policy.CutoffSeason != "spring" {
		t.Fatalf("SaveTermOrders auto-rebuild lost school cutoff: %+v", afterTermSave.Policy)
	}

	// Because no explicit display cutoff was set on first build, lowering school policy to 2026-autumn restores 2026-autumn.
	repo.values[policy.Target{Key: catalog.PolicyPlatformStartTermOrderKey, SchoolID: "school"}] = json.RawMessage(`"2026-autumn"`)
	svc.Policies.Invalidate("")
	restored, err := svc.RebuildDirectory(t.Context(), adminPrincipal, "school", nil)
	if err != nil {
		t.Fatalf("ordinary rebuild after lowering school cutoff: %v", err)
	}
	if restored.Policy.CutoffYear != 2026 || restored.Policy.CutoffSeason != "autumn" {
		t.Fatalf("lowering school policy did not restore non-explicit cutoff: %+v", restored.Policy)
	}

	// Setting an explicit stricter display cutoff (2027-spring) is preserved across subsequent ordinary rebuilds.
	explicitStrict := &catalog.DirectoryPolicy{CutoffYear: 2027, CutoffSeason: "spring"}
	if _, err := svc.RebuildDirectory(t.Context(), adminPrincipal, "school", explicitStrict); err != nil {
		t.Fatalf("explicit strict rebuild: %v", err)
	}
	kept, err := svc.RebuildDirectory(t.Context(), adminPrincipal, "school", nil)
	if err != nil {
		t.Fatalf("ordinary rebuild after explicit strict display policy: %v", err)
	}
	if kept.Policy.CutoffYear != 2027 || kept.Policy.CutoffSeason != "spring" {
		t.Fatalf("ordinary rebuild widened explicit display cutoff: %+v", kept.Policy)
	}

	// Valid early enum policy (2022-autumn) must succeed in RebuildDirectory without invalid_input.
	earlyPolicy := &catalog.DirectoryPolicy{CutoffYear: 2022, CutoffSeason: "autumn"}
	earlyReport, err := svc.RebuildDirectory(t.Context(), adminPrincipal, "school", earlyPolicy)
	if err != nil {
		t.Fatalf("early 2022-autumn RebuildDirectory failed: %v", err)
	}
	if earlyReport.Policy.CutoffYear != 2022 || earlyReport.Policy.CutoffSeason != "autumn" {
		t.Fatalf("unexpected early report policy: %+v", earlyReport.Policy)
	}
}
