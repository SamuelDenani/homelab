// Package portal implements the login portal: a rate-limited login guarding
// a bcrypt password check, and (in later tasks) the HTTP server around it.
package portal

import (
	"sync"
	"time"
)

// Limiter is a fixed-window counter keyed by client IP, guarding POST /login.
//
// bcrypt already makes each attempt expensive, which is the point — but that
// cuts both ways on a 1GB box: a burst of guesses is a burst of CPU the Pi does
// not have. This caps it. Fixed window, not token bucket: the failure mode of a
// slightly generous boundary is one extra guess, and the simplicity is worth
// more than the precision here.
//
// Decision: Allow counts every call, successful logins included. A later
// task wires Allow into the login handler before the password is checked,
// so at the point Allow runs it cannot know whether the attempt will
// succeed — treating "attempted" and "consumed" as the same event is what
// keeps Allow a single call with a plain bool return, instead of a
// two-phase reserve/commit or an outcome parameter threaded through every
// caller. At the plan's actual configuration, NewLimiter(10, time.Minute),
// a person logging in and out normally would need to do it more than ten
// times inside one minute before noticing, and the cost of noticing is a
// wait of at most one window, not a lockout. This was considered and kept
// deliberately, not inherited by default.
type Limiter struct {
	Max    int
	Window time.Duration
	Now    func() time.Time

	mu         sync.Mutex
	windows    map[string]*window
	lastSweep  time.Time // when evictExpired last ran; see the bound in Allow
	sweepCount int       // how many times evictExpired has run; exists for tests
}

type window struct {
	start time.Time
	count int
}

// evictionThreshold caps how many distinct keys accumulate in l.windows
// before Allow bothers sweeping the expired ones out. Each entry is a map
// slot (the key string plus bucket overhead) plus a heap-allocated *window
// (a time.Time and an int) — call it 150-200 bytes all in. A full
// threshold's worth of entries is well under 1MB, a small slice of the
// portal's roughly 64MB budget on the Pi, so this number is not chosen to
// avoid running out of memory outright — it is chosen to keep the O(n)
// sweep rare. Below the threshold, Allow never scans the map at all, which
// matters because an idle portal with a handful of real users should not
// be paying for a scan on every login attempt.
const evictionThreshold = 4096

// NewLimiter builds a Limiter that allows at most max calls to Allow per
// key within window, using the real clock.
func NewLimiter(max int, w time.Duration) *Limiter {
	return &Limiter{Max: max, Window: w, Now: time.Now, windows: map[string]*window{}}
}

// Allow reports whether one more attempt for key is within budget. It
// always counts the call — see the Decision note on Limiter for why.
func (l *Limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.windows == nil {
		l.windows = map[string]*window{}
	}
	now := l.Now()
	allowed := true
	w, ok := l.windows[key]
	switch {
	case !ok || now.Sub(w.start) >= l.Window:
		l.windows[key] = &window{start: now, count: 1}
	case w.count >= l.Max:
		allowed = false
	default:
		w.count++
	}

	// A sweep can only ever free entries whose window has already elapsed,
	// and an entry does not become eligible for that until a full Window
	// after it was created — so sweeping again before a full Window has
	// passed since the last sweep is provably scanning for entries that
	// cannot be there yet. Without this bound, a sustained flood of
	// distinct keys that are all still active (nothing expired yet, so
	// evictExpired frees zero entries every time) would make every single
	// Allow call above evictionThreshold pay the full O(n) scan while
	// holding l.mu — turning the limiter itself into the bottleneck under
	// exactly the load it exists to survive. now.Sub(l.lastSweep) on a
	// zero-value l.lastSweep is huge, so the very first sweep is never
	// blocked by this check — a zero value here means "long ago", not
	// "never allowed."
	if len(l.windows) > evictionThreshold && now.Sub(l.lastSweep) >= l.Window {
		l.evictExpired(now)
		l.lastSweep = now
	}
	return allowed
}

// evictExpired removes windows whose Window has already elapsed. Those are
// exactly the entries Allow would reset on next use anyway, so removing
// them here changes no observable behavior — it only reclaims the memory of
// a key that never comes back. This is the opportunistic alternative to a
// background ticker: it only runs as a side effect of Allow, only once the
// map has grown past evictionThreshold, and at most once per Window (see
// the guard in Allow), so an idle portal never pays for it and a flood
// cannot turn it into per-request O(n) work. Callers must hold l.mu.
func (l *Limiter) evictExpired(now time.Time) {
	l.sweepCount++
	for k, w := range l.windows {
		if now.Sub(w.start) >= l.Window {
			delete(l.windows, k)
		}
	}
}
