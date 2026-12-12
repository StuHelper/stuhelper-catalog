package catalog_test

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sync"
	"testing"
	"time"

	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres"
)

func TestPublicAddressesKeepAliasesAndRequireAdmission(t *testing.T) {
	ctx := context.Background()
	s, admin, in := fixture(t)
	user := c.Principal{Subject: "issuer:student"}
	for i := range in.Objects {
		if in.Objects[i].ID == "course" {
			in.Objects[i].Code = "B240012012"
		}
	}
	if _, err := s.Import(ctx, admin, "seed", in); err != nil {
		t.Fatal(err)
	}
	check := func(address, id, want string) {
		t.Helper()
		r, err := s.ReadAddress(ctx, user, "course", address)
		if err != nil || r.Object.ID != id || r.Object.AddressID != want {
			t.Fatalf("%s: %+v %v", address, r.Object, err)
		}
	}
	check("B240012012", "course", "B240012012")
	if _, err := s.ReadAddress(ctx, user, "course", "course"); !errors.Is(err, c.ErrNotFound) {
		t.Fatalf("an internal identifier cannot serve as an address: %v", err)
	}
	in.Enrollments = nil
	in.Objects = []c.Object{{ID: "second", SchoolID: "school", Kind: "course", Name: "second", Code: "B240012012"}, {ID: "unknown", SchoolID: "school", Kind: "course", Name: "unknown", Code: "path/invalid"}}
	in.Revision++
	if _, err := s.Import(ctx, admin, "duplicates", in); err != nil {
		t.Fatal(err)
	}
	check("B240012012-2", "second", "B240012012-2")
	obj, err := s.ReadResolution(ctx, user, "unknown")
	if err != nil || !regexp.MustCompile(`^course-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`).MatchString(obj.Object.AddressID) {
		t.Fatal(obj, err)
	}
	in.Objects = in.Objects[1:]
	in.Objects[0].Code = "NEW001"
	in.Revision++
	if _, err = s.Import(ctx, admin, "valid", in); err != nil {
		t.Fatal(err)
	}
	check(obj.Object.AddressID, "unknown", "NEW001")
	in.Objects[0].Code = "NEW002"
	in.Revision++
	if _, err = s.Import(ctx, admin, "renumber", in); err != nil {
		t.Fatal(err)
	}
	check("NEW001", "unknown", "NEW002")
	if _, err = s.ReadAddress(ctx, user, "teacher", "NEW002"); !errors.Is(err, c.ErrNotFound) {
		t.Fatal(err)
	}
	s.ReadAccess = &readAccess{revoked: true}
	if _, err = s.ReadAddress(ctx, user, "course", "NEW001"); !errors.Is(err, c.ErrForbidden) {
		t.Fatal(err)
	}
	if _, err = s.ReadAddress(ctx, c.Principal{}, "course", "NEW001"); !errors.Is(err, c.ErrUnauthenticated) {
		t.Fatal(err)
	}
}

func TestAddressMigrationConcurrentTeacherReservations(t *testing.T) {
	repo, db := database(t)
	ctx := context.Background()
	// Simulate a pre-migration schema with existing teachers.
	if _, err := db.Exec(context.Background(), "DROP TRIGGER reserve_public_address ON catalog.objects; DELETE FROM catalog.address_migration_receipt; DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums"); err != nil {
		t.Fatal(err)
	}
	insert := `INSERT INTO catalog.objects(id,school_id,kind,name,department_id,category_id,nature_id,course_id,term_id,term_course_id,class_id,teacher_id,data)
 VALUES($1,'school','teacher','name','','','','','','','','',jsonb_build_object('object',jsonb_build_object('id',$1::text,'school_id','school','kind','teacher','code','staff-code')))`
	if _, err := db.Exec(context.Background(), insert, "legacy"); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var migrated int
	if err := db.QueryRow(context.Background(), "SELECT teachers FROM catalog.address_migration_receipt WHERE version=1").Scan(&migrated); err != nil || migrated != 1 {
		t.Fatal(migrated, err)
	}
	var original string
	if err := db.QueryRow(context.Background(), "SELECT address FROM catalog.addresses WHERE object_id='legacy'").Scan(&original); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), "DELETE FROM catalog.objects WHERE id='legacy'"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for n := range 24 {
		wg.Go(func() {
			if _, err := repo.Pool.Exec(context.Background(), insert, fmt.Sprintf("teacher-%02d", n)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var total, unique, correct, descents int
	err := db.QueryRow(context.Background(), `SELECT count(*),count(DISTINCT address),count(*) FILTER(WHERE address ~ '^teacher-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$'),count(*) FILTER(WHERE address<prev)
 FROM (SELECT address,lag(address) OVER(ORDER BY object_id) prev FROM catalog.addresses) a`).Scan(&total, &unique, &correct, &descents)
	if err != nil || total != 25 || unique != 25 || correct != 25 || descents == 0 {
		t.Fatal(total, unique, correct, descents, err)
	}
	if err = postgres.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	var kept string
	if err = db.QueryRow(context.Background(), "SELECT address FROM catalog.addresses WHERE object_id='legacy'").Scan(&kept); err != nil || kept != original {
		t.Fatal(kept, err)
	}
	var hidden string
	if err = db.QueryRow(context.Background(), "SELECT address FROM catalog.addresses WHERE object_id='teacher-00'").Scan(&hidden); err != nil {
		t.Fatal(err)
	}
	s := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	repo.RequireTeacherDirectory = true
	if _, err = s.ReadAddress(ctx, c.Principal{Subject: "issuer:student"}, "teacher", hidden); !errors.Is(err, c.ErrNotFound) {
		t.Fatal("unmarked teacher", err)
	}
	if _, err = s.ReadAddress(ctx, c.Principal{Subject: "issuer:student"}, "teacher", original); !errors.Is(err, c.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestLegacyNumericTeacherAddressStopsResolvingAfterUpgrade(t *testing.T) {
	ctx := context.Background()
	repo, db := database(t)
	s := &c.Service{Repo: repo, ReadAccess: &readAccess{}}
	admin := c.Principal{Subject: "issuer:admin", Schools: []string{"school"}, CanImport: true}
	user := c.Principal{Subject: "issuer:student"}
	if _, err := s.Import(ctx, admin, "seed", c.Import{
		SchoolID: "school", SourceID: "fixture", Revision: 1, FetchedAt: time.Now(),
		Objects: []c.Object{
			{ID: "school", SchoolID: "school", Kind: "school", Name: "Synthetic School"},
			{ID: "teacher", SchoolID: "school", Kind: "teacher", Name: "Synthetic Teacher"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), `ALTER TABLE catalog.addresses DROP CONSTRAINT IF EXISTS catalog_address_format;
 DELETE FROM catalog.addresses WHERE object_id='teacher';
 DELETE FROM catalog.address_migration_receipt WHERE version=3;
 INSERT INTO catalog.addresses(school_id,kind,address,object_id,base,current) VALUES('school','teacher','12345','teacher','',true);
 DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	if err := postgres.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadAddress(ctx, user, "teacher", "12345"); !errors.Is(err, c.ErrNotFound) {
		t.Fatalf("the previous short numeric address still resolves: %v", err)
	}
	resolution, err := s.ReadResolution(ctx, user, "teacher")
	if err != nil || !regexp.MustCompile(`^teacher-[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`).MatchString(resolution.Object.AddressID) {
		t.Fatalf("the existing teacher has no opaque address: %+v, %v", resolution.Object, err)
	}
	actual, err := s.ReadAddress(ctx, user, "teacher", resolution.Object.AddressID)
	if err != nil || actual.Object.ID != "teacher" {
		t.Fatalf("the opaque address lost the stored teacher identity: %+v, %v", actual.Object, err)
	}
}

func TestProjectedAddressesPublishWithCompletedSourceImport(t *testing.T) {
	s, p, db, _ := projectionFixture(t)
	ctx := context.Background()
	// Production grants the runtime read access to reservations, while the
	// schema owner maintains them in the directory publication transaction.
	var runtimeRole string
	if err := s.Repo.(*postgres.Repository).Pool.QueryRow(context.Background(), "SELECT current_user").Scan(&runtimeRole); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(context.Background(), "REVOKE INSERT,UPDATE,DELETE ON catalog.addresses,catalog.address_migration_receipt FROM "+runtimeRole); err != nil {
		t.Fatal(err)
	}
	page := func(ctx context.Context, key, code string, revision int64) error {
		_, err := s.Import(ctx, p, key, c.Import{SchoolID: "school", SourceID: "source", Revision: revision, FetchedAt: time.Now(),
			Objects: []c.Object{{ID: "course", Kind: "course", SchoolID: "school", DepartmentID: "dept", Name: "Current", Code: code}}})
		return err
	}
	if err := page(ctx, "initial-number", "OLD101", 2); err != nil {
		t.Fatal(err)
	}
	check := func(code string, unpublished ...string) {
		t.Helper()
		expect := func(o c.Object, err error) {
			t.Helper()
			if err != nil || o.Code != code || o.AddressID != code {
				t.Fatalf("want published code and address %s, got %s and %s: %v", code, o.Code, o.AddressID, err)
			}
		}
		expect(s.Read(ctx, p, "course"))
		lookup, err := s.ReadLookup(ctx, p, []string{"course"})
		if err != nil || len(lookup.Items) != 1 {
			t.Fatalf("lookup: %+v %v", lookup, err)
		}
		expect(lookup.Items[0], nil)
		list, err := s.ReadList(ctx, p, c.Filter{Kind: "course", Limit: 20})
		if err != nil || len(list.Items) != 1 {
			t.Fatalf("list: %+v %v", list, err)
		}
		expect(list.Items[0], nil)
		summary, err := s.ReadSummary(ctx, p, "course")
		expect(summary.Object, err)
		recent, err := s.MyRecentCourses(ctx, p)
		if err != nil || len(recent.Items) != 1 {
			t.Fatalf("recent courses: %+v %v", recent, err)
		}
		expect(recent.Items[0].Course, nil)
		teacher, err := s.ReadSummary(ctx, p, "teacher")
		if err != nil || len(teacher.Courses) != 1 || teacher.Courses[0].AddressID != code {
			t.Fatalf("teacher course link: %+v %v", teacher.Courses, err)
		}
		r, err := s.ReadAddress(ctx, p, "course", "OLD101")
		expect(r.Object, err)
		for _, address := range unpublished {
			if _, err := s.ReadAddress(ctx, p, "course", address); !errors.Is(err, c.ErrNotFound) {
				t.Fatalf("unpublished address %s resolved: %v", address, err)
			}
		}
	}
	check("OLD101")
	interrupted := errors.New("synthetic import interruption")
	_, err := s.RunDirectoryImport(ctx, p, "school", "batch", func(importCtx context.Context) error {
		if err := page(importCtx, "first-page", "PENDING101", 3); err != nil {
			return err
		}
		check("OLD101", "PENDING101")
		return interrupted
	})
	if !errors.Is(err, interrupted) {
		t.Fatal(err)
	}
	check("OLD101", "PENDING101")
	_, err = s.RunDirectoryImport(ctx, p, "school", "batch", func(importCtx context.Context) error {
		if err := page(importCtx, "last-page", "NEW201", 4); err != nil {
			return err
		}
		check("OLD101", "PENDING101", "NEW201")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	check("NEW201", "PENDING101")
	resolved, err := s.ReadAddress(ctx, p, "course", "NEW201")
	if err != nil || resolved.Object.AddressID != "NEW201" || resolved.Object.ID != "course" {
		t.Fatalf("new address: %+v %v", resolved, err)
	}
}

type pausedAddressRepository struct {
	*postgres.Repository
	afterLookup func() error
}

func (r pausedAddressRepository) Transaction(ctx context.Context, run func(c.Transaction) error) error {
	return r.Repository.Transaction(ctx, func(tx c.Transaction) error {
		return run(pausedAddressTransaction{tx, r.afterLookup})
	})
}

func (r pausedAddressRepository) ReadSnapshot(ctx context.Context, run func(c.Transaction) error) error {
	return r.Repository.ReadSnapshot(ctx, func(tx c.Transaction) error {
		return run(pausedAddressTransaction{tx, r.afterLookup})
	})
}

type pausedAddressTransaction struct {
	c.Transaction
	afterLookup func() error
}

func (t pausedAddressTransaction) AddressObjectID(school, kind, address string) (string, error) {
	id, err := t.Transaction.AddressObjectID(school, kind, address)
	if err != nil {
		return "", err
	}
	return id, t.afterLookup()
}

func TestAddressResolutionKeepsOnePublishedSnapshot(t *testing.T) {
	s, p, _, _ := projectionFixture(t)
	ctx := context.Background()
	importCode := func(code string, revision int64) error {
		_, err := s.Import(ctx, p, code, c.Import{SchoolID: "school", SourceID: "source", Revision: revision, FetchedAt: time.Now(),
			Objects: []c.Object{{ID: "course", Kind: "course", SchoolID: "school", DepartmentID: "dept", Name: "Current", Code: code}}})
		return err
	}
	if err := importCode("OLD101", 2); err != nil {
		t.Fatal(err)
	}
	reader := &c.Service{Repo: pausedAddressRepository{
		Repository:  s.Repo.(*postgres.Repository),
		afterLookup: func() error { return importCode("NEW201", 3) },
	}, ReadAccess: s.ReadAccess}
	// The writer commits between address lookup and object/alias resolution.
	old, err := reader.ReadAddress(ctx, p, "course", "OLD101")
	if err != nil || old.Object.Code != "OLD101" || old.Object.AddressID != "OLD101" {
		t.Fatalf("in-flight read used two publication snapshots: %+v %v", old.Object, err)
	}
	current, err := s.ReadAddress(ctx, p, "course", "OLD101")
	if err != nil || current.Object.Code != "NEW201" || current.Object.AddressID != "NEW201" {
		t.Fatalf("new read failed to follow the published alias: %+v %v", current.Object, err)
	}
}

func TestAddressMigrationRestoresPublishedCurrentAddress(t *testing.T) {
	s, p, owner, _ := projectionFixture(t)
	ctx := context.Background()
	_, err := s.Import(ctx, p, "initial-code", c.Import{SchoolID: "school", SourceID: "source", Revision: 2, FetchedAt: time.Now(),
		Objects: []c.Object{{ID: "course", Kind: "course", SchoolID: "school", DepartmentID: "dept", Name: "Current", Code: "OLD101"}}})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate upgrading a deployment where the source trigger already changed
	// the current address in the reservation table before the source finished.
	if _, err = owner.Exec(context.Background(), `SELECT catalog.assign_address('school','course','course','SOURCE101');
 DELETE FROM catalog.address_migration_receipt WHERE version=2;
 DROP TABLE catalog.goose_db_version, catalog.schema_migration_checksums`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = postgres.Migrate(ctx, owner); err != nil {
			t.Fatal(err)
		}
		got, err := s.ReadAddress(ctx, p, "course", "OLD101")
		if err != nil || got.Object.Code != "OLD101" || got.Object.AddressID != "OLD101" {
			t.Fatalf("migration did not restore the public head's address: %+v %v", got.Object, err)
		}
	}
	var reserved string
	if err = owner.QueryRow(context.Background(), `SELECT object_id FROM catalog.addresses WHERE school_id='school' AND kind='course' AND address='SOURCE101'`).Scan(&reserved); err != nil || reserved != "course" {
		t.Fatalf("migration recycled a historical reservation: %q %v", reserved, err)
	}
}
