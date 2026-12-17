package approvals

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Id prefixes (plan section 2: ids are shown, copyable, the same everywhere).
const (
	PrefixHeld      = "h-"
	PrefixException = "e-"
)

// ShortLen is how many hex digits of an id the surfaces show; MinPrefix is
// the shortest prefix Resolve accepts.
const (
	ShortLen  = 8
	MinPrefix = 6
)

// NewID mints a 128-bit id under prefix.
func NewID(prefix string) (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("approvals: id: %w", err)
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

// Short is the shown form of an id: its prefix and first ShortLen digits.
// An id without a known prefix is returned whole.
func Short(id string) string {
	for _, p := range []string{PrefixHeld, PrefixException} {
		if rest, ok := strings.CutPrefix(id, p); ok && len(rest) > ShortLen {
			return p + rest[:ShortLen]
		}
	}
	return id
}

// Errors of Resolve.
var (
	ErrNotFound  = errors.New("no request or exception has that id")
	ErrAmbiguous = errors.New("more than one request or exception starts with that id; type more of it")
	ErrTooShort  = fmt.Errorf("type at least %d characters of the id after its prefix", MinPrefix)
)

// Resolve finds the one id in ids that typed names: the whole id, or a
// prefix of at least MinPrefix digits after the id's prefix ("h-3f2a9c").
func Resolve(typed string, ids []string) (string, error) {
	typed = strings.ToLower(strings.TrimSpace(typed))
	for _, id := range ids {
		if id == typed {
			return id, nil
		}
	}
	pfx, rest := "", typed
	for _, p := range []string{PrefixHeld, PrefixException} {
		if r, ok := strings.CutPrefix(typed, p); ok {
			pfx, rest = p, r
		}
	}
	if pfx == "" || len(rest) < MinPrefix {
		if pfx == "" {
			return "", ErrNotFound
		}
		return "", ErrTooShort
	}
	found := ""
	for _, id := range ids {
		if strings.HasPrefix(id, typed) {
			if found != "" {
				return "", ErrAmbiguous
			}
			found = id
		}
	}
	if found == "" {
		return "", ErrNotFound
	}
	return found, nil
}

// Span is how long an Allow lasts.
type Span string

// The spans (Rahul, 2026-12-15: "overridable once, for a while, or always").
const (
	SpanOnce  Span = "once"
	SpanHour  Span = "1h"
	SpanShift Span = "8h"
	SpanWeek  Span = "7d"
	// SpanProject is until removed, in the request's project only (Rahul,
	// 2026-12-15: "once / for a while / for this project / always").
	SpanProject Span = "project"
	SpanAlways  Span = "always"
)

// Spans is the closed list, narrowest first (the order the surfaces offer).
var Spans = []Span{SpanOnce, SpanHour, SpanShift, SpanWeek, SpanProject, SpanAlways}

// spanLife is each span's life; zero for once (no exception) and always
// (no end).
var spanLife = map[Span]time.Duration{
	SpanOnce:    0,
	SpanHour:    time.Hour,
	SpanShift:   8 * time.Hour,
	SpanWeek:    7 * 24 * time.Hour,
	SpanProject: 0,
	SpanAlways:  0,
}

// spanLabel is each span's words on the surfaces.
var spanLabel = map[Span]string{
	SpanOnce:    "Just this once",
	SpanHour:    "For 1 hour",
	SpanShift:   "For 8 hours",
	SpanWeek:    "For 7 days",
	SpanProject: "For this project (until I remove it)",
	SpanAlways:  "Always, in every project (until I remove it)",
}

// ParseSpan reads a span; "" is once.
func ParseSpan(s string) (Span, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return SpanOnce, nil
	}
	for _, sp := range Spans {
		if string(sp) == s {
			return sp, nil
		}
	}
	return "", fmt.Errorf("unknown span %q: use once, 1h, 8h, 7d, project or always", s)
}

// Label is the span's words.
func (s Span) Label() string { return spanLabel[s] }

// Lasting reports whether the span creates an exception.
func (s Span) Lasting() bool { return s != SpanOnce && s != "" }

// Everywhere reports whether an exception of this span covers every project
// (always); every other lasting span is bound to the request's project, when
// it has one.
func (s Span) Everywhere() bool { return s == SpanAlways }

// Until is when an exception of this span made at now ends; zero for
// project and always (and for once, which makes none).
func (s Span) Until(now time.Time) time.Time {
	if d := spanLife[s]; d > 0 {
		return now.Add(d)
	}
	return time.Time{}
}

// States of a request (plan section 2's list, the ones this build reaches).
const (
	StateWaiting   = "waiting"
	StateApproved  = "approved"
	StateRejected  = "rejected"
	StateDismissed = "dismissed"
	StateCovered   = "covered"
	StateExpired   = "expired"
	StateRestarted = "expired_restart"
	StateFailed    = "failed"
)

// stateLabel is each state's words (the one list for web and CLI).
var stateLabel = map[string]string{
	StateWaiting:   "Waiting",
	StateApproved:  "Approved",
	StateRejected:  "Rejected",
	StateDismissed: "Dismissed",
	StateCovered:   "Covered (by an exception)",
	StateExpired:   "Expired",
	StateRestarted: "Expired: Observer restarted",
	StateFailed:    "Approved, but it failed when it ran",
}

// StateLabel is a state's words; an unknown state is shown as it is.
func StateLabel(state string) string {
	if l, ok := stateLabel[state]; ok {
		return l
	}
	return state
}

// Action labels (plan section 2): every button and menu label on the
// Approvals surfaces is one of these.
const (
	ActionApprove = "Approve"
	ActionReject  = "Reject"
	ActionDismiss = "Dismiss"
	ActionRemove  = "Remove"
)

// Detail is one bound field of a held request as the person reads it.
type Detail struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Warn  bool   `json:"warn,omitempty"`
}

// AnyWarn reports whether a detail is marked to look at twice. A request
// with one never takes a lasting span and is never covered by an exception:
// the person sees each such request (an unsandboxed launch, a sign-in
// copied into a box, rule relaxations, a masked secret).
func AnyWarn(details []Detail) bool {
	for _, d := range details {
		if d.Warn {
			return true
		}
	}
	return false
}
