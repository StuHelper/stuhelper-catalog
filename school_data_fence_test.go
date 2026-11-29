package catalog_test

import (
	"context"
	"errors"
	c "github.com/StuHelper/stuhelper-catalog"
	"github.com/StuHelper/stuhelper-catalog/postgres"
	"sync"
	"testing"
	"time"
)

type fenceGrant struct {
	mu      sync.Mutex
	fence   string
	blocked bool
}

func (g *fenceGrant) WithSchoolData(ctx context.Context, _ string, fn func(context.Context, c.SchoolDataScope) error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.blocked {
		return c.ErrForbidden
	}
	return fn(ctx, c.SchoolDataScope{SchoolID: "school", ThroughTermOrderKey: 22003, Fence: g.fence})
}

type termGateRepo struct {
	*postgres.Repository
	entered, release chan struct{}
}
type termGateTx struct {
	c.Transaction
	gate *termGateRepo
}

func (t termGateTx) SchoolTermOrder(school, term string) (int, error) {
	close(t.gate.entered)
	<-t.gate.release
	return 20263, nil
}
func (r *termGateRepo) Transaction(ctx context.Context, fn func(c.Transaction) error) error {
	return r.Repository.Transaction(ctx, func(tx c.Transaction) error { return fn(termGateTx{tx, r}) })
}

type observedPersonalSource struct{ calls int }

func (s *observedPersonalSource) OwnSnapshot(context.Context, string) (c.EnrollmentSnapshot, error) {
	s.calls++
	return c.EnrollmentSnapshot{}, c.ErrUnavailable
}
func TestRevocationDuringPublicTermLookupDiscardsReadBeforePersonalRefresh(t *testing.T) {
	svc, _, _ := fixture(t)
	gate := &termGateRepo{svc.Repo.(*postgres.Repository), make(chan struct{}), make(chan struct{})}
	svc.Repo = gate
	grant := &fenceGrant{fence: "initial"}
	svc.SchoolDataAccess = grant
	source := new(observedPersonalSource)
	svc.EnrollmentSource = source
	result := make(chan error, 1)
	go func() {
		rows, e := svc.MyEnrollments(t.Context(), c.Principal{Subject: "reader"}, "school", "", "term", "", 10)
		if len(rows) != 0 {
			result <- errors.New("returned personal enrollments")
			return
		}
		result <- e
	}()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		t.Fatal("public lookup did not start")
	}
	revoked := make(chan struct{})
	go func() { grant.mu.Lock(); grant.fence = "renewed"; grant.mu.Unlock(); close(revoked) }()
	select {
	case <-revoked:
	case <-time.After(500 * time.Millisecond):
		close(gate.release)
		<-result
		t.Fatal("public term lookup held the authorization lock")
	}
	close(gate.release)
	if e := <-result; !errors.Is(e, c.ErrForbidden) || source.calls != 0 {
		t.Fatalf("in-flight error=%v source reads=%d", e, source.calls)
	}
	grant.mu.Lock()
	grant.blocked = true
	grant.mu.Unlock()
	if _, e := svc.MyEnrollments(t.Context(), c.Principal{Subject: "reader"}, "school", "", "term", "", 10); !errors.Is(e, c.ErrForbidden) || source.calls != 0 {
		t.Fatal("new read reached a personal source")
	}
}
