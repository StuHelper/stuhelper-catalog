// Package catalog owns the public academic directory and private enrollment evidence.
package catalog

import (
	"context"
	"errors"
	"time"
)

var (
	ErrUnauthenticated = errors.New("unauthenticated")
	ErrInput           = errors.New("invalid_input")
	ErrNotFound        = errors.New("not_found")
	ErrForbidden       = errors.New("forbidden")
	ErrConflict        = errors.New("conflict")
	ErrRateLimited     = errors.New("rate_limited")
	ErrUnavailable     = errors.New("unavailable")
)

// Subject is an issuer-qualified account key supplied by verified authentication.
type Principal struct {
	Subject                         string
	Schools                         []string
	CanImport                       bool
	CanMaintain                     bool
	CanReadTeacherSites             bool
	CanRefreshTeacherSites          bool
	CanManageTeacherRefreshSchedule bool
}
type Object struct {
	AddressID   string   `json:"address_id,omitempty"`
	EnglishName string   `json:"english_name,omitempty"`
	FormerCodes []string `json:"former_codes,omitempty"`
	FormerNames []string `json:"former_names,omitempty"`
	Hours       *float64 `json:"hours,omitempty"`

	CourseType        string        `json:"course_type,omitempty"`
	SportsProjectCode string        `json:"sports_project_code,omitempty"`
	TermOrderKey      int           `json:"term_order_key,omitempty"`
	LatestTermID      string        `json:"latest_term_id,omitempty"`
	ScheduleTime      *ScheduleTime `json:"schedule_time,omitempty"`
	Inactive          bool          `json:"inactive,omitempty"`
	CanonicalID       string        `json:"canonical_id,omitempty"`
	ID                string        `json:"id"`
	Kind              string        `json:"kind"`
	SchoolID          string        `json:"school_id"`
	Name              string        `json:"name"`
	Code              string        `json:"code,omitempty"`
	DepartmentID      string        `json:"department_id,omitempty"`
	CategoryID        string        `json:"category_id,omitempty"`
	NatureID          string        `json:"nature_id,omitempty"`
	CourseID          string        `json:"course_id,omitempty"`
	TermID            string        `json:"term_id,omitempty"`
	TermCourseID      string        `json:"term_course_id,omitempty"`
	ClassID           string        `json:"class_id,omitempty"`
	TeacherID         string        `json:"teacher_id,omitempty"`
	Credits           *float64      `json:"credits"`
	Biography         string        `json:"biography,omitempty"`
	Location          string        `json:"location,omitempty"`
	TimeText          string        `json:"time_text,omitempty"`
	Aliases           []string      `json:"aliases"`
	Revision          int64         `json:"revision"`
	UpdatedAt         time.Time     `json:"updated_at"`

	TeacherHomepage *TeacherHomepage `json:"teacher_homepage,omitempty"`
}

// Record retains provenance separately from the public directory projection.
type Record struct {
	Object         Object            `json:"object"`
	SourceID       string            `json:"source_id"`
	SourceRevision int64             `json:"source_revision"`
	Imported       Object            `json:"imported"`
	Manual         map[string]string `json:"manual"`
}
type Enrollment struct {
	TermOrderKey   *int      `json:"term_order_key,omitempty"`
	ID             string    `json:"id"`
	Subject        string    `json:"subject"`
	SchoolID       string    `json:"school_id"`
	CourseID       string    `json:"course_id"`
	TermID         string    `json:"term_id"`
	ClassID        string    `json:"class_id,omitempty"`
	TeacherIDs     []string  `json:"teacher_ids"`
	SourceID       string    `json:"source_id"`
	SourceRevision int64     `json:"source_revision"`
	FetchedAt      time.Time `json:"fetched_at"`
	Active         bool      `json:"active"`
}
type Import struct {
	SeparateCourseNames bool         `json:"separate_course_names,omitempty"`
	PreviewToken        string       `json:"preview_token,omitempty"`
	SchoolID            string       `json:"school_id"`
	SourceID            string       `json:"source_id"`
	Revision            int64        `json:"revision"`
	FetchedAt           time.Time    `json:"fetched_at"`
	Objects             []Object     `json:"objects"`
	Enrollments         []Enrollment `json:"enrollments"`
}
type ImportResult struct {
	ID                   string `json:"id"`
	Objects              int    `json:"objects"`
	Enrollments          int    `json:"enrollments"`
	PreservedCorrections int    `json:"preserved_corrections"`
}
type Filter struct {
	// IDs limits trusted module name lookup; HTTP callers cannot bypass their read scope.
	IDs                                                                                           []string
	Kind, SchoolID, DepartmentID, CategoryID, NatureID, CourseID, TermID, TeacherID, Query, After string
	TermCourseID, ClassID                                                                         string
	IncludeInactive                                                                               bool
	Limit                                                                                         int
}
type Lookup struct {
	Items      []Object `json:"items"`
	MissingIDs []string `json:"missing_ids"`
}
type Summary struct {
	Object        Object      `json:"object"`
	School        Object      `json:"school"`
	Department    *Object     `json:"department"`
	Categories    []Object    `json:"categories"`
	Natures       []Object    `json:"natures"`
	Courses       []Reference `json:"courses"`
	Teachers      []Reference `json:"teachers"`
	CourseCount   int         `json:"course_count"`
	TeacherCount  int         `json:"teacher_count"`
	OfferingCount int         `json:"offering_count"`
}

// PublicSummary exposes course/teacher relationships without teaching counts.
// Summary keeps the complete facts for maintenance and trusted module callers.
type PublicSummary struct {
	Object       Object      `json:"object"`
	School       Object      `json:"school"`
	Department   *Object     `json:"department"`
	Categories   []Object    `json:"categories"`
	Natures      []Object    `json:"natures"`
	Courses      []Reference `json:"courses"`
	Teachers     []Reference `json:"teachers"`
	CourseCount  int         `json:"course_count"`
	TeacherCount int         `json:"teacher_count"`
}
type Page struct {
	Items []Object `json:"items"`
	Next  string   `json:"next"`
}
type Correction struct {
	Revision     int64    `json:"revision"`
	Name         *string  `json:"name,omitempty"`
	Biography    *string  `json:"biography,omitempty"`
	DepartmentID *string  `json:"department_id,omitempty"`
	CategoryID   *string  `json:"category_id,omitempty"`
	NatureID     *string  `json:"nature_id,omitempty"`
	Code         *string  `json:"code,omitempty"`
	Credits      *float64 `json:"credits,omitempty"`
	ClearCredits bool     `json:"clear_credits,omitempty"`
	ResetFields  []string `json:"reset_fields,omitempty"`
}
type Event struct {
	Reason, Result                     string
	ID, Subject, Type, SchoolID, Actor string
	Revision                           int64
	Time                               time.Time
	HomepageChanges                    *TeacherHomepageAuditChanges `json:"homepage_changes,omitempty"`
}
type Replay struct {
	Digest  string
	Result  []byte
	Until   time.Time
	Expires bool `json:"expires,omitempty"`
}
type Repository interface {
	ListCursorKey(context.Context) ([]byte, error)
	Transaction(context.Context, func(Transaction) error) error
}

type snapshotRepository interface {
	ReadSnapshot(context.Context, func(Transaction) error) error
}

type Transaction interface {
	RecordView(string, Object, time.Time) (bool, error)
	DiscoveryCurrent(string, []string) ([]DiscoveryDocument, error)
	Timetable(string, string) (Timetable, error)
	SchoolTermOrder(school, term string) (int, error)
	SchoolTermPeriods(school string, limit int) ([]SchoolTermPeriod, error)
	SaveTimetable(Timetable) error
	OwnScheduleMeetings(owner, school string, ids []string, limit, through int) ([]EnrollmentMeeting, error)
	OwnedReferences(subject, school string, ids []string, through int) ([]string, error)
	ReferenceNames(ids []string) ([]Reference, error)
	PublicObject(string) (Object, error)
	AddressObjectID(school, kind, address string) (string, error)
	ResolveIDs(string) ([]string, error)
	MergeAliases(string, string, string, time.Time, string) (int, error)
	Lock(string) error
	Object(string) (Record, error)
	SaveObject(Record) error
	AdvanceSourceRevision(string, int64) error
	List(Filter) ([]Object, error)
	Lookup([]string) ([]Object, error)
	Summary(Object) (Summary, error)
	HasAssignment(string, string) (bool, error)
	ActiveSourceEnrollments(subject, school, source string, limit, through int) ([]Enrollment, error)
	Enrollment(string) (Enrollment, error)
	SaveEnrollment(Enrollment) error
	Enrollments(subject, school, course, term, after string, limit, through int) ([]Enrollment, error)
	Replay(string) (Replay, error)
	SaveReplay(string, Replay) error
	Event(Event) error
}
