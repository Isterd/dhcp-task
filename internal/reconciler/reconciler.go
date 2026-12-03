package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
)

// Backoff of enforce and of apply retries; constants by design (spec).
const (
	baseDelay = time.Second
	maxDelay  = 5 * time.Minute
	factor    = 2
	// quietReset: this long without external changes resets the backoff.
	quietReset = 5 * time.Minute
)

// culprits is logged when the file keeps being rewritten (resolv-conf §3).
const culprits = "likely a DHCP client rewriting resolv.conf: dhclient (supersede domain-name-servers), " +
	"NetworkManager ([main] dns=none), dhcpcd (nohook resolv.conf), systemd-networkd ([DHCPv4] UseDNS=no)"

var (
	errSignalsClosed = errors.New("watcher signals closed")
	errUnknownPolicy = errors.New("unknown drift policy")
)

// Policy is what to do when the file drifts from desired.
type Policy string

// Drift policies, as in the drift_policy config key.
const (
	PolicyReport  Policy = "report"
	PolicyEnforce Policy = "enforce"
)

// Service is what the reconciler needs from dns.Service.
type Service interface {
	// Observe reads the file, records an external change if its
	// fingerprint is new, and returns the result.
	Observe(ctx context.Context) (dns.Observation, error)
	// Reapply re-checks the status under the write lock and writes desired
	// only if the file still needs it.
	Reapply(ctx context.Context) (dns.Observation, error)
	// CheckWrites catches the backup up and reports whether writes can be
	// accepted now (nil) or why not.
	CheckWrites(ctx context.Context) error
}

// Health receives the write health.
type Health interface {
	SetWriteServing(serving bool)
}

// Config is the reconciler's configuration.
type Config struct {
	Policy Policy
	// CheckInterval is how often CheckWrites runs (rescan_interval).
	CheckInterval time.Duration
}

// Reconciler runs the drift loop.
type Reconciler struct {
	cfg     Config
	svc     Service
	health  Health
	signals <-chan struct{}
	now     func() time.Time
	log     *slog.Logger
}

// New returns a Reconciler fed by the watcher's signals.
func New(cfg Config, svc Service, health Health, signals <-chan struct{},
	now func() time.Time, log *slog.Logger,
) (*Reconciler, error) {
	switch cfg.Policy {
	case PolicyReport, PolicyEnforce:
	default:
		return nil, fmt.Errorf("%w: %q", errUnknownPolicy, cfg.Policy)
	}

	return &Reconciler{cfg: cfg, svc: svc, health: health, signals: signals, now: now, log: log}, nil
}

// Run loops until ctx is done; it returns nil then, and an error if the
// signal channel closes while ctx is still live.
func (r *Reconciler) Run(ctx context.Context) error {
	l := &loop{r: r, startPending: true, retry: time.NewTimer(time.Hour)}
	l.retry.Stop()
	defer l.retry.Stop()
	check := time.NewTicker(r.cfg.CheckInterval)
	defer check.Stop()

	l.checkWrites(ctx)
	l.observe(ctx)

	for {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-r.signals:
			if !ok {
				if ctx.Err() != nil {
					return nil
				}

				return errSignalsClosed
			}
			l.observe(ctx)
		case <-l.retry.C:
			l.pending = false
			l.reapply(ctx)
		case <-check.C:
			l.checkWrites(ctx)
		}
	}
}

// backoff is a doubling delay with a counter of how often it was used.
type backoff struct {
	delay time.Duration
	count int
}

// next returns the delay to wait now and doubles the following one.
func (b *backoff) next() time.Duration {
	if b.delay == 0 {
		b.delay = baseDelay
	}
	d := b.delay
	b.delay = min(factor*b.delay, maxDelay)
	b.count++

	return d
}

// peek returns the delay next would return, without using it.
func (b *backoff) peek() time.Duration {
	if b.delay == 0 {
		return baseDelay
	}

	return b.delay
}

func (b *backoff) reset() { *b = backoff{} }

// loop is the state of one Run; only Run's goroutine touches it.
type loop struct {
	r        *Reconciler
	retry    *time.Timer
	pending  bool
	deadline time.Time // when the armed retry fires
	// drift backs off enforce against a file rewritten again and again;
	// applyRetry backs off retries of our own failed applies. They are
	// separate so that one does not inflate or reset the other.
	drift      backoff
	applyRetry backoff
	// startPending: the startup apply-once (Q7) has not been decided yet.
	startPending bool
	lastExternal time.Time
	lastReapply  time.Time
	serving      *bool
}

// observe asks the service to look at the file. The first successful
// observation finishes an apply interrupted by a crash (Q7): with desired
// committed and the file not carrying it, apply once under any policy.
func (l *loop) observe(ctx context.Context) {
	obs, err := l.r.svc.Observe(ctx)
	if err != nil {
		l.r.log.Warn("cannot observe resolv.conf", "err", err)

		return
	}
	if l.startPending {
		l.startPending = false
		if obs.Desired.Generation > 0 && drifted(obs) {
			l.r.log.Warn("resolv.conf differs from desired at startup, applying once",
				"status", obs.Status, "reason", obs.Reason, "generation", obs.Desired.Generation)
			l.reapply(ctx)

			return
		}
	}
	if obs.ExternalChange {
		now := l.r.now()
		// Quiet is measured from the later of the last external change and
		// our last reapply: the wait we imposed ourselves is not quiet.
		last := l.lastExternal
		if l.lastReapply.After(last) {
			last = l.lastReapply
		}
		if !last.IsZero() && now.Sub(last) >= quietReset {
			l.drift.reset()
		}
		l.lastExternal = now
	}
	l.decide(obs)
}

func (l *loop) reapply(ctx context.Context) {
	obs, err := l.r.svc.Reapply(ctx)
	if err != nil {
		l.schedule(&l.applyRetry, err)

		return
	}
	l.lastReapply = l.r.now()
	if !obs.ApplyPending {
		l.applyRetry.reset()
	}
	l.decide(obs)
}

// decide schedules a reapply when the observation calls for one.
func (l *loop) decide(obs dns.Observation) {
	switch {
	case obs.Status == dns.StatusUnmanaged:
		return
	case obs.ApplyPending:
		// Our own unfinished write: retry under any policy.
		l.schedule(&l.applyRetry, nil)
	case l.r.cfg.Policy == PolicyEnforce && obs.Desired.Generation > 0 && drifted(obs):
		l.schedule(&l.drift, nil)
	case drifted(obs) && obs.ExternalChange:
		l.r.log.Info("resolv.conf drifted from desired, reporting only",
			"status", obs.Status, "reason", obs.Reason, "policy", l.r.cfg.Policy)
	}
}

// schedule arms the retry timer with b's next delay. A repeat is logged:
// for drift with the likely culprits, for a failed apply with its error.
//
// One timer serves both backoffs: an armed retry is kept unless b wants to
// run sooner, so a fresh apply failure is not held behind a 5-minute
// drift wait.
func (l *loop) schedule(b *backoff, applyErr error) {
	now := l.r.now()
	if l.pending && !now.Add(b.peek()).Before(l.deadline) {
		return
	}
	d := b.next()
	l.pending = true
	l.deadline = now.Add(d)
	l.retry.Reset(d)
	switch {
	case b == &l.applyRetry:
		attrs := []any{"attempt", b.count, "next_in", d}
		if applyErr != nil {
			attrs = append(attrs, "err", applyErr)
		}
		l.r.log.Warn("applying desired to resolv.conf failed, retrying", attrs...)
	case b.count > 1:
		l.r.log.Warn("resolv.conf keeps being rewritten, backing off",
			"reapplies", b.count, "next_in", d, "hint", culprits)
	}
}

func (l *loop) checkWrites(ctx context.Context) {
	err := l.r.svc.CheckWrites(ctx)
	serving := err == nil
	if l.serving == nil || *l.serving != serving {
		if serving {
			l.r.log.Info("writes accepted")
		} else {
			l.r.log.Warn("writes not accepted", "err", err)
		}
	}
	l.serving = &serving
	l.r.health.SetWriteServing(serving)
}

// drifted: the file does not carry desired (a missing file counts).
func drifted(obs dns.Observation) bool {
	return obs.Status == dns.StatusDrifted || (obs.Status == dns.StatusUnknown && !obs.FileExists)
}
