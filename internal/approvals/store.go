package approvals

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/fsatomic"
)

// FileName is the register's file name beside the store.
const FileName = "approvals.json"

// Bounds of the register.
const (
	// MaxHistory is how many decided requests History keeps.
	MaxHistory = 500
	// HistoryAge is how long a decided request stays in History.
	HistoryAge = 90 * 24 * time.Hour
	// EndedExceptionAge is how long a removed or ended exception is still
	// listed (greyed) before it leaves the register.
	EndedExceptionAge = 7 * 24 * time.Hour
	// MaxExceptions bounds the live exceptions.
	MaxExceptions = 200
)

// Exception lets a later request of one kind and subject run without a
// hold, until it ends or the person removes it.
type Exception struct {
	ID string `json:"id"`
	// Kind is the held-action kind (the route it was asked on) and KindLabel
	// its words.
	Kind      string `json:"kind"`
	KindLabel string `json:"kind_label"`
	// Subject is what the exception is bound to inside the kind (the
	// SandHold node, the tool and folder of a launch); "" binds the kind
	// alone (an action on this machine with no operand).
	Subject string `json:"subject"`
	// Project is the project folder it is bound to; "" covers every
	// project (always, or a request with no project).
	Project   string    `json:"project,omitempty"`
	Span      Span      `json:"span"`
	CreatedAt time.Time `json:"created_at"`
	// Until is when it ends; zero for always.
	Until time.Time `json:"until,omitempty"`
	// RequestID is the request the person approved to make it.
	RequestID string `json:"request_id"`
	DecidedBy string `json:"decided_by"`
	Via       string `json:"via"`
	// Uses counts the requests it covered.
	Uses      int        `json:"uses"`
	LastUsed  *time.Time `json:"last_used,omitempty"`
	RemovedAt *time.Time `json:"removed_at,omitempty"`
}

// Active reports whether the exception covers requests at now.
func (e Exception) Active(now time.Time) bool {
	if e.RemovedAt != nil {
		return false
	}
	return e.Until.IsZero() || now.Before(e.Until)
}

// Record is one request in History (and, while it waits, the register's
// note of it, so a restart can say "Expired: Observer restarted").
type Record struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	KindLabel string   `json:"kind_label"`
	Subject   string   `json:"subject,omitempty"`
	Project   string   `json:"project,omitempty"`
	What      string   `json:"what"`
	Details   []Detail `json:"details,omitempty"`
	// Agent is who asked (the agent's session when known).
	Agent     string     `json:"agent,omitempty"`
	State     string     `json:"state"`
	OpenedAt  time.Time  `json:"opened_at"`
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	Via       string     `json:"via,omitempty"`
	Span      Span       `json:"span,omitempty"`
	// ExceptionID is the exception the decision made, or the one that
	// covered the request.
	ExceptionID string `json:"exception_id,omitempty"`
	// ResultStatus is the HTTP status the approved action answered.
	ResultStatus int `json:"result_status,omitempty"`
}

// fileShape is the file's JSON.
type fileShape struct {
	Version    int         `json:"version"`
	Exceptions []Exception `json:"exceptions"`
	History    []Record    `json:"history"`
}

// Store is the register. Safe for concurrent use. A Store with an empty
// path keeps everything in memory (tests, a dashboard without a store).
type Store struct {
	mu   sync.Mutex
	path string
	now  func() time.Time
	data fileShape
}

// Open reads the register at path (a missing file is an empty register).
// Requests the file still lists as waiting were held by an earlier daemon:
// their holds died with it, so they move to History as "Expired: Observer
// restarted".
func Open(path string, now func() time.Time) (*Store, error) {
	if now == nil {
		now = time.Now
	}
	s := &Store{path: path, now: now, data: fileShape{Version: 1}}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the daemon's own register beside its store
	switch {
	case errors.Is(err, os.ErrNotExist):
		return s, nil
	case err != nil:
		return nil, fmt.Errorf("approvals: read %s: %w", path, err)
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, fmt.Errorf("approvals: %s is not an approvals register: %w", path, err)
	}
	t := now()
	changed := false
	for i := range s.data.History {
		if s.data.History[i].State == StateWaiting {
			s.data.History[i].State = StateRestarted
			s.data.History[i].ClosedAt = &t
			changed = true
		}
	}
	if changed {
		s.mu.Lock()
		err = s.saveLocked()
		s.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return s, nil
}

// saveLocked prunes and writes the register.
func (s *Store) saveLocked() error {
	now := s.now()
	ex := s.data.Exceptions[:0]
	for _, e := range s.data.Exceptions {
		end := e.Until
		if e.RemovedAt != nil {
			end = *e.RemovedAt
		}
		if !end.IsZero() && now.Sub(end) > EndedExceptionAge {
			continue
		}
		ex = append(ex, e)
	}
	s.data.Exceptions = ex
	h := s.data.History[:0]
	for _, r := range s.data.History {
		if r.State != StateWaiting && now.Sub(r.OpenedAt) > HistoryAge {
			continue
		}
		h = append(h, r)
	}
	if over := len(h) - MaxHistory; over > 0 {
		h = h[over:]
	}
	s.data.History = h
	if s.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	return fsatomic.WriteFile(s.path, raw, fsatomic.Options{Fsync: true, OwnerOnly: true})
}

// Covering returns the live exception that covers a request of kind and
// subject in project, and counts the use. A request with a detail marked to
// look at twice is never covered.
func (s *Store) Covering(kind, subject, project string, details []Detail) (Exception, bool) {
	if AnyWarn(details) {
		return Exception{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for i := len(s.data.Exceptions) - 1; i >= 0; i-- {
		e := &s.data.Exceptions[i]
		if e.Kind != kind || e.Subject != subject || !e.Active(now) || (e.Project != "" && e.Project != project) {
			continue
		}
		e.Uses++
		t := now
		e.LastUsed = &t
		_ = s.saveLocked() // a lost use count never stops the request
		return *e, true
	}
	return Exception{}, false
}

// AddException records a lasting allow; it returns the exception made.
func (s *Store) AddException(e Exception) (Exception, error) {
	if !e.Span.Lasting() {
		return Exception{}, errors.New("approvals: a once approval makes no exception")
	}
	if e.Span.Everywhere() {
		e.Project = ""
	} else if e.Span == SpanProject && e.Project == "" {
		return Exception{}, errors.New("approvals: this request names no project, so it cannot be allowed for this project")
	}
	id, err := NewID(PrefixException)
	if err != nil {
		return Exception{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	live := 0
	for _, x := range s.data.Exceptions {
		if x.Active(now) {
			live++
		}
	}
	if live >= MaxExceptions {
		return Exception{}, fmt.Errorf("approvals: %d exceptions are in force; remove one first", live)
	}
	e.ID, e.CreatedAt, e.Until, e.RemovedAt = id, now, e.Span.Until(now), nil
	s.data.Exceptions = append(s.data.Exceptions, e)
	return e, s.saveLocked()
}

// RemoveException ends an exception now.
func (s *Store) RemoveException(typed string) (Exception, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]string, 0, len(s.data.Exceptions))
	for _, e := range s.data.Exceptions {
		ids = append(ids, e.ID)
	}
	id, err := Resolve(typed, ids)
	if err != nil {
		return Exception{}, err
	}
	now := s.now()
	for i := range s.data.Exceptions {
		e := &s.data.Exceptions[i]
		if e.ID != id {
			continue
		}
		if !e.Active(now) {
			return *e, fmt.Errorf("exception %s has already ended", Short(e.ID))
		}
		t := now
		e.RemovedAt = &t
		return *e, s.saveLocked()
	}
	return Exception{}, ErrNotFound
}

// Exceptions lists the register's exceptions, live ones first, newest first.
func (s *Store) Exceptions() []Exception {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	out := append([]Exception(nil), s.data.Exceptions...)
	sort.SliceStable(out, func(i, j int) bool {
		ai, aj := out[i].Active(now), out[j].Active(now)
		if ai != aj {
			return ai
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

// Open records a request that now waits for the person.
func (s *Store) Opened(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r.State = StateWaiting
	if r.OpenedAt.IsZero() {
		r.OpenedAt = s.now()
	}
	s.data.History = append(s.data.History, r)
	return s.saveLocked()
}

// Closed moves a request to its final state. A request the register never
// saw opened (a hold made before the register existed) is added.
func (s *Store) Closed(r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.now()
	r.ClosedAt = &t
	for i := range s.data.History {
		if s.data.History[i].ID == r.ID {
			old := s.data.History[i]
			if r.OpenedAt.IsZero() {
				r.OpenedAt = old.OpenedAt
			}
			if len(r.Details) == 0 {
				r.Details = old.Details
			}
			if r.What == "" {
				r.What = old.What
			}
			if r.Kind == "" {
				r.Kind, r.KindLabel, r.Subject = old.Kind, old.KindLabel, old.Subject
			}
			if r.Project == "" {
				r.Project = old.Project
			}
			if r.Agent == "" {
				r.Agent = old.Agent
			}
			s.data.History[i] = r
			return s.saveLocked()
		}
	}
	if r.OpenedAt.IsZero() {
		r.OpenedAt = t
	}
	s.data.History = append(s.data.History, r)
	return s.saveLocked()
}

// Get returns a request's record.
func (s *Store) Get(id string) (Record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.data.History) - 1; i >= 0; i-- {
		if s.data.History[i].ID == id {
			return s.data.History[i], true
		}
	}
	return Record{}, false
}

// History lists the decided requests, newest first.
func (s *Store) History() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Record, 0, len(s.data.History))
	for i := len(s.data.History) - 1; i >= 0; i-- {
		if s.data.History[i].State != StateWaiting {
			out = append(out, s.data.History[i])
		}
	}
	return out
}

// Waiting lists the records still marked waiting (the caller drops those
// whose hold is gone: Expire).
func (s *Store) Waiting() []Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Record
	for _, r := range s.data.History {
		if r.State == StateWaiting {
			out = append(out, r)
		}
	}
	return out
}

// Expire marks every waiting record whose id is not in live as expired (its
// hold ran out unanswered).
func (s *Store) Expire(live map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	t := s.now()
	for i := range s.data.History {
		r := &s.data.History[i]
		if r.State == StateWaiting && !live[r.ID] {
			r.State, r.ClosedAt = StateExpired, &t
			changed = true
		}
	}
	if changed {
		_ = s.saveLocked()
	}
}

// IDs lists every id the register knows (records and exceptions), for
// Resolve.
func (s *Store) IDs() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.data.History)+len(s.data.Exceptions))
	for _, r := range s.data.History {
		out = append(out, r.ID)
	}
	for _, e := range s.data.Exceptions {
		out = append(out, e.ID)
	}
	return out
}

// SubjectOf builds a subject from labelled parts, skipping empty ones
// ("tool=claude · folder=/w/p").
func SubjectOf(parts ...[2]string) string {
	var b []string
	for _, p := range parts {
		if strings.TrimSpace(p[1]) != "" {
			b = append(b, p[0]+"="+p[1])
		}
	}
	return strings.Join(b, " · ")
}
