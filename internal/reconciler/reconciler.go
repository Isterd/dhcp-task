package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/logattr"
)

const (
	baseDelay  = time.Second
	maxDelay   = 5 * time.Minute
	factor     = 2
	quietReset = 5 * time.Minute
)

// Logged when DHCP keeps rewriting the file (resolv-conf §3).
const culprits = "likely a DHCP client rewriting resolv.conf: dhclient (supersede domain-name-servers), " +
	"NetworkManager ([main] dns=none), dhcpcd (nohook resolv.conf), systemd-networkd ([DHCPv4] UseDNS=no)"

var (
	errSignalsClosed = errors.New("watcher signals closed")
	errUnknownPolicy = errors.New("unknown drift policy")
)

type Policy string

const (
	PolicyReport  Policy = "report"
	PolicyEnforce Policy = "enforce"
)

type Service interface {
	Observe(ctx context.Context) (dns.Observation, error)
	// Reapply re-checks under the write lock and writes only if still needed.
	Reapply(ctx context.Context) (dns.Observation, error)
	// CheckWrites heals the backup; nil means writes are accepted.
	CheckWrites(ctx context.Context) error
}

type Health interface {
	SetWriteServing(serving bool)
}

type Config struct {
	Policy        Policy
	CheckInterval time.Duration
}

type Reconciler struct {
	cfg     Config
	svc     Service
	health  Health
	signals <-chan struct{}
	recheck chan struct{}
	now     func() time.Time
	log     *slog.Logger
}

func New(
	cfg Config,
	svc Service,
	health Health,
	signals <-chan struct{},
	now func() time.Time,
	log *slog.Logger,
) (*Reconciler, error) {
	switch cfg.Policy {
	case PolicyReport, PolicyEnforce:
	default:
		return nil, fmt.Errorf("%w: %q", errUnknownPolicy, cfg.Policy)
	}

	return &Reconciler{
		cfg:     cfg,
		svc:     svc,
		health:  health,
		signals: signals,
		recheck: make(chan struct{}, 1),
		now:     now,
		log:     log,
	}, nil
}

// CheckWritesNow asks Run for a write check without waiting for the next
// interval, e.g. when a cluster primary opens writes.
func (r *Reconciler) CheckWritesNow() {
	select {
	case r.recheck <- struct{}{}:
	default:
	}
}

// Run returns nil on cancellation.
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
		case <-r.recheck:
			l.checkWrites(ctx)
		}
	}
}

type backoff struct {
	delay time.Duration
	count int
}

func (b *backoff) next() time.Duration {
	if b.delay == 0 {
		b.delay = baseDelay
	}

	d := b.delay
	b.delay = min(factor*b.delay, maxDelay)
	b.count++

	return d
}

func (b *backoff) peek() time.Duration {
	if b.delay == 0 {
		return baseDelay
	}

	return b.delay
}

func (b *backoff) reset() { *b = backoff{} }

type loop struct {
	r        *Reconciler
	retry    *time.Timer
	pending  bool
	deadline time.Time // when the armed retry fires
	// Separate backoffs so that one does not inflate or reset the other.
	drift        backoff
	applyRetry   backoff
	startPending bool
	lastExternal time.Time
	lastReapply  time.Time
	serving      *bool
}

// The first successful observation decides the startup apply-once.
func (l *loop) observe(ctx context.Context) {
	obs, err := l.r.svc.Observe(ctx)
	if err != nil {
		l.r.log.Warn("cannot observe resolv.conf", logattr.Err, err)

		return
	}

	if l.startPending {
		l.startPending = false
		// OwnContent: we wrote or imported this file, so its drift is no
		// apply interrupted by a crash; a bootstrap import keeps the file.
		if obs.Desired.Generation > 0 && drifted(obs) && !obs.OwnContent {
			l.r.log.Warn(
				"resolv.conf differs from desired at startup, applying once",
				logattr.Status, obs.Status,
				logattr.Reason, obs.Reason,
				logattr.Generation, obs.Desired.Generation,
			)
			l.reapply(ctx)

			return
		}
	}

	if obs.ExternalChange {
		now := l.r.now()
		// Our own wait is not quiet: measure from the later of the two.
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
		l.r.log.Info(
			"resolv.conf drifted from desired, reporting only",
			logattr.Status, obs.Status,
			logattr.Reason, obs.Reason,
			"policy", l.r.cfg.Policy,
		)
	}
}

// One timer serves both backoffs; it is re-armed only to run sooner, so an
// apply retry is not held behind a 5-minute drift wait.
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
			attrs = append(attrs, logattr.Err, applyErr)
		}

		l.r.log.Warn("applying desired to resolv.conf failed, retrying", attrs...)
	case b.count > 1:
		l.r.log.Warn(
			"resolv.conf keeps being rewritten, backing off",
			"reapplies", b.count,
			"next_in", d,
			"hint", culprits,
		)
	}
}

func (l *loop) checkWrites(ctx context.Context) {
	err := l.r.svc.CheckWrites(ctx)

	serving := err == nil
	if l.serving == nil || *l.serving != serving {
		switch {
		case serving:
			l.r.log.Info("writes accepted")
		case errors.Is(err, dns.ErrPrimaryUnavailable):
			// A cluster primary polling its followers: the normal start.
			l.r.log.Info("writes not accepted yet", logattr.Err, err)
		default:
			l.r.log.Warn("writes not accepted", logattr.Err, err)
		}
	}

	l.serving = &serving
	l.r.health.SetWriteServing(serving)
}

// An empty desired may clear existing DNS only when an explicit removal
// was persisted. Legacy empty states and rolled-back bootstrap imports
// must not wipe a DHCP-provided list.
func drifted(obs dns.Observation) bool {
	if len(obs.Desired.Servers) == 0 && len(obs.Applied) > 0 && !obs.Desired.ApplyEmpty {
		return false
	}

	return obs.Status == dns.StatusDrifted || (obs.Status == dns.StatusUnknown && !obs.FileExists)
}
