package engine

import (
	"errors"
	"sync"
	"testing"
)

type task string

func (c task) ID() string  { return string(c) }
func (task) Actor() string { return "operator" }

type memory struct {
	state   State[Record[task]]
	fail    bool
	stages  int
	offline bool
}

func (m *memory) Load() (State[Record[task]], error) { return m.state, nil }
func (m *memory) Save(s State[Record[task]]) error {
	if m.fail {
		return errors.New("disk full")
	}
	m.state = s
	return nil
}
func (*memory) Validate(task) error { return nil }
func (m *memory) Stage(c task, actor, pending string) (string, bool, error) {
	m.stages++
	return "v1", pending != "", nil
}
func (m *memory) Publish(string) error {
	if m.offline {
		return errors.New("unreachable")
	}
	return nil
}
func start(t *testing.T, m *memory) *Engine[task] {
	t.Helper()
	e, err := Open[task](m, m)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
func TestCompetingDecisions(t *testing.T) {
	m := new(memory)
	e := start(t, m)
	if _, _, err := e.Submit("a"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, action := range []string{"approve", "reject"} {
		wg.Go(func() {
			if _, err := e.Decide("a", action, Decision{ApprovedBy: "lead", Reason: "defer"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	r := e.Snapshot().Requests["a"]
	if len(r.Audit) != 2 || !(r.Status == "rejected" && m.stages == 0 || r.Status == "awaiting-sync" && m.stages == 1) {
		t.Fatalf("inconsistent decision: %+v", r)
	}
}
func TestFailedSaveAndRecovery(t *testing.T) {
	m := &memory{fail: true}
	e := start(t, m)
	if _, _, err := e.Submit("a"); !errors.Is(err, ErrStore) || len(e.Snapshot().Requests) != 0 {
		t.Fatalf("failed save: %v", err)
	}
	m.fail = false
	r, created, err := e.Submit("a")
	if err != nil || !created {
		t.Fatal(err)
	}
	r.Audit[0].Actor = "changed"
	m.fail = true
	if _, err = e.Decide("a", "reject", Decision{Reason: "defer"}); !errors.Is(err, ErrStore) {
		t.Fatal(err)
	}
	saved := e.Snapshot().Requests["a"]
	if saved.Status != "pending-approval" || saved.Audit[0].Actor != "operator" {
		t.Fatal(saved)
	}
}
func TestRetrySharedRevisionAfterRestart(t *testing.T) {
	m := &memory{offline: true}
	e := start(t, m)
	for _, id := range []task{"a", "b"} {
		if _, _, err := e.Submit(id); err != nil {
			t.Fatal(err)
		}
		if _, err := e.Decide(id.ID(), "approve", Decision{ApprovedBy: "lead"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.SetLink(true); err != nil {
		t.Fatal(err)
	}
	if s := e.Snapshot(); s.LastError == "" || s.Pending != "v1" {
		t.Fatal(s)
	}
	m.offline = false
	e = start(t, m)
	if err := e.Retry(); err != nil {
		t.Fatal(err)
	}
	for _, r := range e.Snapshot().Requests {
		if r.Status != "delivered" {
			t.Fatal(r)
		}
	}
}
