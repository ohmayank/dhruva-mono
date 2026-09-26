// Package engine coordinates governed changes for one delivery target.
// Change values must be immutable. The caller authenticates privileged operations.
package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	ErrNotFound = errors.New("request not found")
	ErrInvalid  = errors.New("invalid request")
	ErrConflict = errors.New("change conflict")
	ErrStore    = errors.New("save state")
)

type Change interface {
	comparable
	ID() string
	Actor() string
}

type Store[T Change] interface {
	Load() (State[Record[T]], error)
	Save(State[Record[T]]) error
}

// Adapter validates submissions and stages revisions. When pending is set,
// Stage may reuse that revision but must refuse to replace it.
// Return existing=true for a no-op that needs no new publication.
type Adapter[T Change] interface {
	Validate(T) error
	Stage(change T, approver, pending string) (revision string, existing bool, err error)
	Publish(revision string) error
}

type Record[T Change] struct {
	Change T
	Progress
}
type Progress struct {
	Status     string  `json:"status"`
	Reason     string  `json:"reason,omitempty"`
	ApprovedBy string  `json:"approved_by,omitempty"`
	Revision   string  `json:"revision,omitempty"`
	Audit      []Event `json:"audit"`
}

type Event struct {
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Actor    string    `json:"actor"`
	Reason   string    `json:"reason,omitempty"`
	Revision string    `json:"revision,omitempty"`
}

type State[R any] struct {
	LinkUp        bool         `json:"link_up"`
	LinkChangedAt time.Time    `json:"link_changed_at,omitempty"`
	Pending       string       `json:"pending,omitempty"`
	Delivered     string       `json:"delivered,omitempty"`
	Attempts      int          `json:"attempts"`
	LastError     string       `json:"last_error,omitempty"`
	Requests      map[string]R `json:"requests,omitempty"`
}

type Decision struct {
	ApprovedBy string `json:"approved_by"`
	Reason     string `json:"reason"`
	Status     string `json:"status"`
	Revision   string `json:"revision"`
	Reporter   string `json:"reporter"`
}

type Engine[T Change] struct {
	mu      sync.Mutex
	state   State[Record[T]]
	store   Store[T]
	adapter Adapter[T]
}

func Open[T Change](store Store[T], adapter Adapter[T]) (*Engine[T], error) {
	state, err := store.Load()
	if err != nil {
		return nil, err
	}
	if state.Requests == nil {
		state.Requests = make(map[string]Record[T])
	}
	return &Engine[T]{state: state, store: store, adapter: adapter}, nil
}

func (r Record[T]) clone() Record[T] {
	r.Audit = slices.Clone(r.Audit)
	return r
}

func (e *Engine[T]) Snapshot() State[Record[T]] {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.state
	s.Requests = maps.Clone(s.Requests)
	for id, r := range s.Requests {
		s.Requests[id] = r.clone()
	}
	return s
}

func (r *Record[T]) transition(status, actor, reason string) {
	r.Status = status
	r.Audit = append(r.Audit, Event{At: time.Now().UTC(), Status: status, Actor: actor, Reason: reason, Revision: r.Revision})
}

// Persist before exposing a transition or attempting delivery.
func (e *Engine[T]) save(s State[Record[T]]) error {
	if err := e.store.Save(s); err != nil {
		return fmt.Errorf("%w: %w", ErrStore, err)
	}
	e.state = s
	return nil
}

func (e *Engine[T]) put(r Record[T]) error {
	s := e.state
	s.Requests = maps.Clone(s.Requests)
	s.Requests[r.Change.ID()] = r
	return e.save(s)
}

func (e *Engine[T]) Submit(c T) (Record[T], bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r := Record[T]{Change: c}
	if err := e.adapter.Validate(c); err != nil {
		return r, false, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if old, ok := e.state.Requests[c.ID()]; ok {
		if old.Change != c {
			return r, false, ErrConflict
		}
		return old.clone(), false, nil
	}
	r.transition("pending-approval", c.Actor(), "request accepted")
	err := e.put(r)
	return r.clone(), err == nil, err
}

func (e *Engine[T]) Decide(id, action string, d Decision) (Record[T], error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.state.Requests[id]
	if !ok {
		return r, ErrNotFound
	}
	r = r.clone()
	if action == "outcome" {
		if r.Status != "delivered" && r.Status != "confirmed" && r.Status != "failed" {
			return r, fmt.Errorf("%w: outcome requires delivery", ErrConflict)
		}
		if (d.Status != "confirmed" && d.Status != "failed") || d.Revision != r.Revision || strings.TrimSpace(d.Reporter) == "" || (d.Status == "failed" && strings.TrimSpace(d.Reason) == "") {
			return r, fmt.Errorf("%w: invalid station outcome", ErrInvalid)
		}
		r.Reason = d.Reason
		r.transition(d.Status, d.Reporter, d.Reason)
	} else if r.Status != "pending-approval" {
		return r, nil
	} else if action == "reject" {
		if strings.TrimSpace(d.Reason) == "" {
			return r, fmt.Errorf("%w: rejection reason is required", ErrInvalid)
		}
		r.Reason = d.Reason
		r.transition("rejected", "approver", d.Reason)
	} else if action == "approve" {
		result, _, err := e.apply(r, d.ApprovedBy)
		return result, err
	} else {
		return r, ErrInvalid
	}
	return r.clone(), e.put(r)
}

// ApplyApproved is for trusted, pre-authorized callers only.
func (e *Engine[T]) ApplyApproved(c T, approver string) (Record[T], bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if old, ok := e.state.Requests[c.ID()]; ok {
		if old.Change != c || old.Revision == "" {
			return Record[T]{Change: c}, false, ErrConflict
		}
		return old.clone(), true, nil
	}
	return e.apply(Record[T]{Change: c}, approver)
}

func (e *Engine[T]) apply(r Record[T], approver string) (Record[T], bool, error) {
	if strings.TrimSpace(approver) == "" {
		return r, false, fmt.Errorf("%w: approved_by is required", ErrInvalid)
	}
	s := e.state
	rev, existing, err := e.adapter.Stage(r.Change, approver, s.Pending)
	if err != nil {
		return r, false, fmt.Errorf("%w: %w", ErrConflict, err)
	}
	if rev == "" || (s.Pending != "" && s.Pending != rev) {
		return r, false, ErrConflict
	}
	r.ApprovedBy, r.Revision = approver, rev
	status := "awaiting-sync"
	if rev == s.Delivered {
		status = "delivered"
	} else if existing && s.Pending == "" {
		status = "already-generated"
	} else if s.Pending == "" {
		s.Pending, s.Attempts, s.LastError = rev, 0, ""
	}
	r.transition(status, approver, "approved revision")
	s.Requests = maps.Clone(s.Requests)
	s.Requests[r.Change.ID()] = r
	if err := e.save(s); err != nil {
		return r.clone(), existing, err
	}
	err = e.deliver()
	return e.state.Requests[r.Change.ID()].clone(), existing, err
}

func (e *Engine[T]) SetLink(up bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.state
	if s.LinkUp != up {
		s.LinkChangedAt = time.Now().UTC()
	}
	s.LinkUp = up
	if err := e.save(s); err != nil {
		return err
	}
	return e.deliver()
}

func (e *Engine[T]) Retry() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.deliver()
}

func (e *Engine[T]) deliver() error {
	s := e.state
	if !s.LinkUp || s.Pending == "" {
		return nil
	}
	s.Attempts++
	if err := e.adapter.Publish(s.Pending); err != nil {
		s.LastError = err.Error()
	} else {
		s.Requests = maps.Clone(s.Requests)
		for id, r := range s.Requests {
			if r.Revision == s.Pending && (r.Status == "awaiting-sync" || r.Status == "already-generated") {
				r = r.clone()
				r.transition("delivered", "station-sync", "revision delivered")
				s.Requests[id] = r
			}
		}
		s.Delivered, s.Pending, s.LastError = s.Pending, "", ""
	}
	return e.save(s)
}

// MapState converts records for an application-specific storage or wire format.
func MapState[A, B any](s State[A], convert func(A) B) State[B] {
	out := State[B]{LinkUp: s.LinkUp, LinkChangedAt: s.LinkChangedAt, Pending: s.Pending, Delivered: s.Delivered, Attempts: s.Attempts, LastError: s.LastError, Requests: make(map[string]B, len(s.Requests))}
	for id, r := range s.Requests {
		out.Requests[id] = convert(r)
	}
	return out
}
