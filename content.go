package catalog

import (
	"context"
	"slices"
	"strings"
	"time"
)

// ContentAccess resolves the served school from current server-owned facts.
// Internal catalog facts remain available to authorized module composition.
type ContentAccess interface {
	Scope(context.Context, Principal, string) (string, error)
}

// Teaching details remain available through scoped maintenance and owner-only
// APIs. Trusted module ports also need them to validate enrollment and reviews.
func teachingDetail(kind string) bool {
	return kind == "term_course" || kind == "class" || kind == "assignment" || kind == "schedule"
}

func publicFilter(f Filter) error {
	if teachingDetail(f.Kind) || f.TermCourseID != "" || f.ClassID != "" {
		return ErrForbidden
	}
	return nil
}

type resolvedSchoolContextKey struct{}

// WithResolvedSchool attaches an output slot that receives the school ID
// resolved by live ContentAccess during a read operation.
func WithResolvedSchool(ctx context.Context, out *string) context.Context {
	if out == nil {
		return ctx
	}
	return context.WithValue(ctx, resolvedSchoolContextKey{}, out)
}

func (s *Service) readScope(ctx context.Context, p Principal, requested string) (string, error) {
	if p.Subject == "" {
		return "", ErrUnauthenticated
	}
	if s.ReadAccess == nil {
		return "", ErrUnavailable
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	school, e := s.ReadAccess.Scope(callCtx, p, requested)
	if e != nil {
		return "", e
	}
	if !ValidID(school) || requested != "" && requested != school {
		return "", ErrUnavailable
	}
	if slot, ok := ctx.Value(resolvedSchoolContextKey{}).(*string); ok && slot != nil {
		*slot = school
	}
	return school, nil
}
func (s *Service) readObject(ctx context.Context, p Principal, id string) (Object, error) {
	school, e := s.readScope(ctx, p, "")
	if e != nil {
		return Object{}, e
	}
	_, _, floor, e := s.StartTermCutoff(ctx, school)
	if e != nil {
		return Object{}, e
	}
	return s.readObjectInSchool(ctx, school, floor, id)
}

func (s *Service) readObjectInSchool(ctx context.Context, school string, floor int, id string) (Object, error) {
	var out Object
	err := s.readPublicObjectInSchool(ctx, school, floor, id, false, func(_ Transaction, object Object) error {
		out = object
		return nil
	})
	return out, err
}

func (s *Service) readPublicObject(ctx context.Context, p Principal, id string, consistent bool, read func(Transaction, Object) error) error {
	school, e := s.readScope(ctx, p, "")
	if e != nil {
		return e
	}
	_, _, floor, e := s.StartTermCutoff(ctx, school)
	if e != nil {
		return e
	}
	return s.readPublicObjectInSchool(ctx, school, floor, id, consistent, read)
}

func (s *Service) readPublicObjectInSchool(ctx context.Context, school string, floor int, id string, consistent bool, read func(Transaction, Object) error) error {
	if !ValidID(id) {
		return ErrInput
	}
	ctx = WithFirstTermOrderKey(ctx, floor)
	return s.Repo.Transaction(ctx, func(t Transaction) error {
		if port, ok := t.(TeacherRefreshTransaction); consistent && ok {
			if err := port.BeginTeacherRefreshSnapshot(); err != nil {
				return err
			}
		}
		object, err := t.PublicObject(id)
		if err != nil {
			return err
		}
		if teachingDetail(object.Kind) || object.Inactive || object.Kind == "term" && object.TermOrderKey < floor {
			return ErrNotFound
		}
		if object.SchoolID != school {
			return ErrForbidden
		}
		return read(t, object)
	})
}
func (s *Service) ReadList(ctx context.Context, p Principal, f Filter) (Page, error) {
	start := time.Now()
	school, e := s.readScope(ctx, p, f.SchoolID)
	s.observeDirectory(ctx, "authorization", start, e)
	if e != nil {
		return Page{}, e
	}
	if e := publicFilter(f); e != nil {
		return Page{}, e
	}
	if len(f.After) > 1024 {
		return Page{}, ErrInput
	}
	f.SchoolID = school
	f.IncludeInactive = false
	f.Query = strings.TrimSpace(f.Query)
	_, _, floor, e := s.StartTermCutoff(ctx, school)
	if e != nil {
		return Page{}, e
	}
	ctx = WithFirstTermOrderKey(ctx, floor)
	scopeFilter := f
	scopeFilter.After, scopeFilter.Limit = "", 0
	scope := "catalog.objects.v1:" + digest([]any{p.Subject, scopeFilter})
	cursor, e := openListCursor[string](ctx, s.Repo, scope, f.After)
	if e != nil {
		return Page{}, e
	}
	f.After = cursor.Position
	page, e := s.List(ctx, f)
	if e != nil || page.Next == "" {
		return page, e
	}
	if cursor.Page+1 >= maxListPages {
		page.Next = ""
		return page, nil
	}
	page.Next, e = sealListCursor(ctx, s.Repo, scope, listCursor[string]{Position: page.Next, Page: cursor.Page + 1})
	if e != nil {
		return Page{}, e
	}
	return page, nil
}
func (s *Service) ReadLookup(ctx context.Context, p Principal, ids []string) (Lookup, error) {
	school, e := s.readScope(ctx, p, "")
	if e != nil {
		return Lookup{}, e
	}
	_, _, floor, e := s.StartTermCutoff(ctx, school)
	if e != nil {
		return Lookup{}, e
	}
	return s.readLookupInSchool(ctx, school, floor, ids)
}

func (s *Service) readLookupInSchool(ctx context.Context, school string, floor int, ids []string) (Lookup, error) {
	ctx = WithFirstTermOrderKey(ctx, floor)
	out, e := s.Lookup(ctx, ids)
	if e != nil {
		return Lookup{}, e
	}
	visible := make([]Object, 0, len(out.Items))
	for _, item := range out.Items {
		if teachingDetail(item.Kind) || item.Inactive || item.Kind == "term" && item.TermOrderKey < floor {
			out.MissingIDs = append(out.MissingIDs, item.ID)
			continue
		}
		if item.SchoolID != school {
			return Lookup{}, ErrForbidden
		}
		visible = append(visible, item)
	}
	out.Items = visible
	slices.Sort(out.MissingIDs)
	return out, nil
}
func (s *Service) Read(ctx context.Context, p Principal, id string) (Object, error) {
	object, e := s.readObject(ctx, p, id)
	if e != nil {
		return object, e
	}
	s.recordView(ctx, p, object)
	s.recordRecentCourse(ctx, p, object)
	return object, nil
}

func (s *Service) ReadWithTeacherHomepage(ctx context.Context, p Principal, id string) (Object, error) {
	var out Object
	err := s.readPublicObject(ctx, p, id, true, func(t Transaction, object Object) error {
		if err := attachTeacherHomepage(t, &object); err != nil {
			return err
		}
		out = object
		return nil
	})
	if err != nil {
		return Object{}, err
	}
	s.recordView(ctx, p, out)
	s.recordRecentCourse(ctx, p, out)
	return out, nil
}

func (s *Service) ReadSummary(ctx context.Context, p Principal, id string) (PublicSummary, error) {
	return s.readSummary(ctx, p, id, false)
}

func (s *Service) ReadSummaryWithTeacherHomepage(ctx context.Context, p Principal, id string) (PublicSummary, error) {
	return s.readSummary(ctx, p, id, true)
}

func (s *Service) readSummary(ctx context.Context, p Principal, id string, homepage bool) (PublicSummary, error) {
	out, err := s.loadPublicSummary(ctx, p, id, homepage)
	if err != nil {
		return PublicSummary{}, err
	}
	s.recordView(ctx, p, out.Object)
	s.recordRecentCourse(ctx, p, out.Object)
	return out, nil
}

func (s *Service) loadPublicSummary(ctx context.Context, p Principal, id string, homepage bool) (PublicSummary, error) {
	school, e := s.readScope(ctx, p, "")
	if e != nil {
		return PublicSummary{}, e
	}
	_, _, floor, e := s.StartTermCutoff(ctx, school)
	if e != nil {
		return PublicSummary{}, e
	}
	return s.loadPublicSummaryInSchool(ctx, school, floor, id, homepage)
}

func (s *Service) loadPublicSummaryInSchool(ctx context.Context, school string, floor int, id string, homepage bool) (PublicSummary, error) {
	var summary Summary
	e := s.readPublicObjectInSchool(ctx, school, floor, id, homepage, func(t Transaction, object Object) error {
		if object.Kind != "course" && object.Kind != "teacher" {
			return ErrInput
		}
		var err error
		summary, err = t.Summary(object)
		if err != nil {
			return err
		}
		if homepage {
			return attachTeacherHomepage(t, &summary.Object)
		}
		return nil
	})
	if e != nil {
		return PublicSummary{}, e
	}
	dept := summary.Department
	if dept != nil && dept.Inactive {
		dept = nil
	}
	courses := summary.Courses
	if courses == nil {
		courses = []Reference{}
	}
	teachers := summary.Teachers
	if teachers == nil {
		teachers = []Reference{}
	}
	return PublicSummary{
		Object: summary.Object, School: summary.School, Department: dept,
		Categories: summary.Categories, Natures: summary.Natures,
		Courses: courses, Teachers: teachers,
		CourseCount: summary.CourseCount, TeacherCount: summary.TeacherCount,
	}, nil
}
func (s *Service) ReadResolution(ctx context.Context, p Principal, id string) (Resolution, error) {
	school, e := s.readScope(ctx, p, "")
	if e != nil {
		return Resolution{}, e
	}
	out, e := s.Resolve(ctx, id)
	if e != nil {
		return Resolution{}, e
	}
	if teachingDetail(out.Object.Kind) || out.Object.Inactive {
		return Resolution{}, ErrNotFound
	}
	if out.Object.SchoolID != school {
		return Resolution{}, ErrForbidden
	}
	return out, nil
}

func maintainRead(p Principal) error {
	if p.Subject == "" {
		return ErrUnauthenticated
	}
	if !p.CanMaintain || len(p.Schools) == 0 {
		return ErrForbidden
	}
	return nil
}
func (s *Service) AdminRead(ctx context.Context, p Principal, id string) (Object, error) {
	ctx = teacherMaintenanceContext(ctx)
	if e := maintainRead(p); e != nil {
		return Object{}, e
	}
	out, e := s.Get(ctx, id)
	if e != nil {
		return Object{}, e
	}
	if !allowed(p, out.SchoolID) {
		return Object{}, ErrForbidden
	}
	return out, nil
}
func (s *Service) AdminList(ctx context.Context, p Principal, f Filter) (Page, error) {
	ctx = teacherMaintenanceContext(ctx)
	if e := maintainRead(p); e != nil {
		return Page{}, e
	}
	if !ValidID(f.SchoolID) {
		return Page{}, ErrInput
	}
	if !allowed(p, f.SchoolID) {
		return Page{}, ErrForbidden
	}
	return s.List(ctx, f)
}
func (s *Service) AdminLookup(ctx context.Context, p Principal, ids []string) (Lookup, error) {
	ctx = teacherMaintenanceContext(ctx)
	if e := maintainRead(p); e != nil {
		return Lookup{}, e
	}
	out, e := s.Lookup(ctx, ids)
	if e != nil {
		return Lookup{}, e
	}
	for _, item := range out.Items {
		if !allowed(p, item.SchoolID) {
			return Lookup{}, ErrForbidden
		}
	}
	return out, nil
}
func (s *Service) AdminSummary(ctx context.Context, p Principal, id string) (Summary, error) {
	ctx = teacherMaintenanceContext(ctx)
	if _, e := s.AdminRead(ctx, p, id); e != nil {
		return Summary{}, e
	}
	return s.Summary(ctx, id)
}
func (s *Service) AdminResolution(ctx context.Context, p Principal, id string) (Resolution, error) {
	ctx = teacherMaintenanceContext(ctx)
	if _, e := s.AdminRead(ctx, p, id); e != nil {
		return Resolution{}, e
	}
	return s.Resolve(ctx, id)
}
