package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"
	_ "time/tzdata"
)

const teacherRefreshScheduleZone = "Asia/Shanghai"

type TeacherRefreshSchedulePolicy struct {
	Enabled       bool  `json:"enabled"`
	Days          []int `json:"days"`
	StartMinute   int   `json:"start_minute"`
	WindowMinutes int   `json:"window_minutes"`
}

type TeacherRefreshSchedule struct {
	Revision  int64                        `json:"revision"`
	TimeZone  string                       `json:"time_zone"`
	UpdatedAt *time.Time                   `json:"updated_at"`
	Policy    TeacherRefreshSchedulePolicy `json:"policy"`
}

type TeacherRefreshScheduleInput struct {
	ExpectedRevision int64                        `json:"expected_revision"`
	Policy           TeacherRefreshSchedulePolicy `json:"policy"`
}

type TeacherRefreshScheduleTransaction interface {
	TeacherRefreshSchedule(string) (TeacherRefreshSchedule, error)
	SaveTeacherRefreshSchedule(string, TeacherRefreshSchedule) error
	TeacherRefreshScheduledSince(string, time.Time) (bool, error)
}

func schedulePort(t Transaction) (TeacherRefreshScheduleTransaction, error) {
	port, ok := t.(TeacherRefreshScheduleTransaction)
	if !ok {
		return nil, ErrUnavailable
	}
	return port, nil
}

func (p TeacherRefreshSchedulePolicy) valid() bool {
	if len(p.Days) == 0 || len(p.Days) > 28 || p.StartMinute < 0 || p.StartMinute >= 1440 ||
		p.WindowMinutes < 5 || p.WindowMinutes > 120 || p.StartMinute+p.WindowMinutes > 1440 {
		return false
	}
	var seen [29]bool
	for _, day := range p.Days {
		if day < 1 || day > 28 || seen[day] {
			return false
		}
		seen[day] = true
	}
	return true
}

func readTeacherRefreshSchedule(port TeacherRefreshScheduleTransaction, school string) (TeacherRefreshSchedule, error) {
	plan, err := port.TeacherRefreshSchedule(school)
	if err != nil {
		return plan, err
	}
	plan.TimeZone = teacherRefreshScheduleZone
	if plan.Revision == 0 {
		plan.Policy = TeacherRefreshSchedulePolicy{Days: []int{1}, StartMinute: 690, WindowMinutes: 15}
	} else if plan.UpdatedAt == nil || !plan.Policy.valid() {
		return TeacherRefreshSchedule{}, ErrUnavailable
	}
	return plan, nil
}

func (s *Service) teacherRefreshScheduleAccess(ctx context.Context, p Principal, school, action string) error {
	return s.teacherRefreshAccess(ctx, p, school, action,
		p.CanManageTeacherRefreshSchedule && slices.Contains(s.TeacherRefreshScheduleSchools, school))
}

func (s *Service) ReadTeacherRefreshSchedule(ctx context.Context, p Principal, school string) (TeacherRefreshSchedule, error) {
	var out TeacherRefreshSchedule
	const action = "refresh-schedule-viewed"
	if err := s.teacherRefreshScheduleAccess(ctx, p, school, action); err != nil {
		return out, err
	}
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		port, err := schedulePort(t)
		if err != nil {
			return err
		}
		out, err = readTeacherRefreshSchedule(port, school)
		if err != nil {
			return err
		}
		return s.teacherRefreshAudit(t, p, school, action, "teacher-refresh-schedule/"+school, "success")
	})
	return out, err
}

func (s *Service) SetTeacherRefreshSchedule(ctx context.Context, p Principal, school, key string, in TeacherRefreshScheduleInput) (TeacherRefreshSchedule, error) {
	var out TeacherRefreshSchedule
	const action = "refresh-schedule-updated"
	if err := s.teacherRefreshScheduleAccess(ctx, p, school, action); err != nil {
		return out, err
	}
	if !ValidKey(key) || in.ExpectedRevision < 0 || !in.Policy.valid() {
		return out, ErrInput
	}
	in.Policy.Days = slices.Clone(in.Policy.Days)
	slices.Sort(in.Policy.Days)
	replayKey := "teacher-refresh-schedule:" + digest([]string{p.Subject, school, key})
	fingerprint := digest(in)
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if err := t.Lock("teacher-refresh"); err != nil {
			return err
		}
		cached, err := t.Replay(replayKey)
		if err == nil {
			if cached.Digest != fingerprint {
				return ErrConflict
			}
			return json.Unmarshal(cached.Result, &out)
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		port, err := schedulePort(t)
		if err != nil {
			return err
		}
		current, err := readTeacherRefreshSchedule(port, school)
		if err != nil {
			return err
		}
		if current.Revision != in.ExpectedRevision || current.Revision == math.MaxInt64 {
			return ErrConflict
		}
		now := s.now()
		out = TeacherRefreshSchedule{Revision: current.Revision + 1, TimeZone: teacherRefreshScheduleZone, UpdatedAt: &now, Policy: in.Policy}
		if err = port.SaveTeacherRefreshSchedule(school, out); err != nil {
			return err
		}
		jobs, err := refreshPort(t)
		if err != nil {
			return err
		}
		active, err := jobs.ActiveTeacherRefresh()
		if err != nil {
			return err
		}
		if active != nil && active.SchoolID == school && active.Status == "queued" && active.Trigger == "scheduled" {
			if err := s.finishExpiredTeacherRefresh(t, jobs, active, now); err != nil {
				return err
			}
		}
		if err := t.Event(Event{ID: replayKey, Subject: "teacher-refresh-schedule/" + school, Type: "catalog.teacher-sites." + action + ".v1", SchoolID: school, Actor: p.Subject, Result: "success", Revision: out.Revision, Time: now}); err != nil {
			return err
		}
		data, err := json.Marshal(out)
		if err != nil {
			return ErrUnavailable
		}
		return t.SaveReplay(replayKey, Replay{Digest: fingerprint, Result: data})
	})
	return out, err
}

func (plan TeacherRefreshSchedule) currentWindow(now time.Time) (time.Time, time.Time, error) {
	if !plan.Policy.Enabled || plan.UpdatedAt == nil {
		return time.Time{}, time.Time{}, nil
	}
	zone, err := time.LoadLocation(teacherRefreshScheduleZone)
	if err != nil {
		return time.Time{}, time.Time{}, ErrUnavailable
	}
	local := now.In(zone)
	if !slices.Contains(plan.Policy.Days, local.Day()) {
		return time.Time{}, time.Time{}, nil
	}
	start := time.Date(local.Year(), local.Month(), local.Day(), plan.Policy.StartMinute/60, plan.Policy.StartMinute%60, 0, 0, zone)
	if !start.After(*plan.UpdatedAt) || now.Before(start) || !now.Before(start.Add(time.Duration(plan.Policy.WindowMinutes)*time.Minute)) {
		return time.Time{}, time.Time{}, nil
	}
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, zone)
	return start, month, nil
}

// QueueScheduledTeacherRefresh reports no job when the fixed wake-up is not due.
// Its school grant and configured worker must both match the current schedule.
func (s *Service) QueueScheduledTeacherRefresh(ctx context.Context, p Principal, school string) (*TeacherRefreshRun, error) {
	if !p.CanImport || !p.CanRefreshTeacherSites || !allowed(p, school) || !slices.Contains(s.TeacherRefreshScheduleSchools, school) {
		return nil, ErrForbidden
	}
	var out *TeacherRefreshRun
	err := s.Repo.Transaction(ctx, func(t Transaction) error {
		if err := t.Lock("teacher-refresh"); err != nil {
			return err
		}
		port, err := schedulePort(t)
		if err != nil {
			return err
		}
		plan, err := readTeacherRefreshSchedule(port, school)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		start, month, err := plan.currentWindow(now)
		if err != nil || start.IsZero() {
			return err
		}
		used, err := port.TeacherRefreshScheduledSince(school, month)
		if err != nil || used {
			return err
		}
		jobs, err := refreshPort(t)
		if err != nil {
			return err
		}
		id := "teacher-refresh-" + digest([]string{"scheduled", school, month.Format("2006-01")})
		if _, err := jobs.TeacherRefresh(id); !errors.Is(err, ErrNotFound) {
			return err
		}
		active, err := s.expireTeacherRefresh(t, jobs)
		if err != nil || active != nil {
			return err
		}
		run := TeacherRefreshRun{ID: id, SchoolID: school, Mode: "incremental", Trigger: "scheduled", Status: "queued", RequestedAt: now, DeadlineAt: now.Add(TeacherRefreshTimeout), ScheduleRevision: plan.Revision}
		if err := jobs.SaveTeacherRefresh(run); err != nil {
			return err
		}
		out = &run
		return s.teacherRefreshAudit(t, p, school, "triggered", id, "success")
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) teacherRefreshScheduleClaimable(t Transaction, run *TeacherRefreshRun, now time.Time) (bool, error) {
	if !slices.Contains(s.TeacherRefreshScheduleSchools, run.SchoolID) || run.ScheduleRevision == 0 {
		return false, nil
	}
	port, err := schedulePort(t)
	if err != nil {
		return false, err
	}
	plan, err := readTeacherRefreshSchedule(port, run.SchoolID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil || plan.Revision != run.ScheduleRevision {
		return false, err
	}
	start, _, err := plan.currentWindow(now)
	return !start.IsZero() && !run.RequestedAt.Before(start) && !now.Before(run.RequestedAt), err
}
