package logbudget

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Options configures Wrap.
type Options struct {
	// Limit is how many times one line may be written per Window. Zero or
	// less turns the cap off: Wrap then returns the handler unchanged.
	Limit int
	// Window is the period Limit applies to. Zero means one minute.
	Window time.Duration
	// MinLevel is the lowest level the cap applies to; lines below it pass
	// untouched. The zero value is slog.LevelInfo, so debug output, which a
	// person asked for line by line, is never held back.
	MinLevel slog.Level
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// maxKeys bounds the memory of distinct lines. Past it the memo is reset,
// which at worst lets a repeating line through for one more window.
const maxKeys = 2048

// Budget is one set of counts. Handlers wrapped by the same Budget count a
// line together, which is what a process wants when each of its loops
// builds its own logger over the same output.
type Budget struct {
	st *state
}

// New returns a Budget, or nil when opts.Limit turns the cap off. A nil
// Budget wraps nothing, so a caller needs no special case.
func New(opts Options) *Budget {
	if opts.Limit <= 0 {
		return nil
	}
	if opts.Window <= 0 {
		opts.Window = time.Minute
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Budget{st: &state{opts: opts, keys: map[key]*entry{}}}
}

// Wrap returns a handler that passes records to next under this budget.
func (b *Budget) Wrap(next slog.Handler) slog.Handler {
	if b == nil || next == nil {
		return next
	}
	return &handler{next: next, st: b.st}
}

// Wrap returns a handler that passes records to next under a budget of its
// own.
func Wrap(next slog.Handler, opts Options) slog.Handler {
	return New(opts).Wrap(next)
}

type key struct {
	level slog.Level
	msg   string
}

type entry struct {
	windowStart time.Time
	written     int
	held        int
}

// state is shared by a handler and every handler derived from it with
// WithAttrs or WithGroup, so a logger and its children count one line once.
type state struct {
	opts Options
	mu   sync.Mutex
	keys map[key]*entry
}

// decision is what to do with one record.
type decision struct {
	// write: pass the record on.
	write bool
	// notice: this is the first record held back in its window.
	notice bool
	// heldBefore is how many records of this line were held back in the
	// window that just ended; reported before the record that follows.
	heldBefore int
}

// decide applies the rule to one record and updates the counts.
func (s *state) decide(k key, now time.Time) decision {
	s.mu.Lock()
	defer s.mu.Unlock()
	e := s.keys[k]
	if e == nil {
		if len(s.keys) >= maxKeys {
			s.keys = map[key]*entry{}
		}
		e = &entry{windowStart: now}
		s.keys[k] = e
	}
	var d decision
	if now.Sub(e.windowStart) >= s.opts.Window {
		d.heldBefore = e.held
		e.windowStart, e.written, e.held = now, 0, 0
	}
	if e.written < s.opts.Limit {
		e.written++
		d.write = true
		return d
	}
	e.held++
	d.notice = e.held == 1
	return d
}

type handler struct {
	next slog.Handler
	st   *state
}

// Enabled implements slog.Handler.
func (h *handler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

// WithAttrs implements slog.Handler.
func (h *handler) WithAttrs(as []slog.Attr) slog.Handler {
	return &handler{next: h.next.WithAttrs(as), st: h.st}
}

// WithGroup implements slog.Handler.
func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{next: h.next.WithGroup(name), st: h.st}
}

// Handle implements slog.Handler.
func (h *handler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level < h.st.opts.MinLevel {
		return h.next.Handle(ctx, r)
	}
	now := h.st.opts.Now()
	d := h.st.decide(key{r.Level, r.Message}, now)
	if d.heldBefore > 0 {
		n := slog.NewRecord(r.Time, r.Level, "log line repeated; repeats were held back", 0)
		n.AddAttrs(slog.String("line", r.Message), slog.Int("held_back", d.heldBefore),
			slog.String("window", h.st.opts.Window.String()))
		if err := h.next.Handle(ctx, n); err != nil {
			return err
		}
	}
	if d.write {
		return h.next.Handle(ctx, r)
	}
	if d.notice {
		n := slog.NewRecord(r.Time, r.Level, "log line is repeating; further repeats in this window are held back and counted", 0)
		n.AddAttrs(slog.String("line", r.Message), slog.Int("limit", h.st.opts.Limit),
			slog.String("window", h.st.opts.Window.String()))
		return h.next.Handle(ctx, n)
	}
	return nil
}
