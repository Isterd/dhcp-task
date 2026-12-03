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
	l := &loop{r: r, delay: baseDelay, retry: time.NewTimer(time.Hour)}
	l.retry.Stop()
	defer l.retry.Stop()
	check := time.NewTicker(r.cfg.CheckInterval)
	defer check.Stop()

	l.checkWrites(ctx)
	l.start(ctx)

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

// loop is the state of one Run; only Run's goroutine touches it.
type loop struct {
	r            *Reconciler
	retry        *time.Timer
	pending      bool
	delay        time.Duration
	reapplies    int
	lastExternal time.Time
	serving      *bool
}

// start finishes an apply interrupted by a crash (Q7): with desired
// committed and the file not matching, apply once under any policy.
func (l *loop) start(ctx context.Context) {
	obs, err := l.r.svc.Observe(ctx)
	if err != nil {
		l.r.log.Warn("cannot observe resolv.conf at startup", "err", err)

		return
	}
	if obs.Desired.Generation == 0 || !drifted(obs) {
		l.decide(obs)

		return
	}
	l.r.log.Warn("resolv.conf differs from desired at startup, applying once",
		"status", obs.Status, "reason", obs.Reason, "generation", obs.Desired.Generation)
	l.reapply(ctx)
}

func (l *loop) observe(ctx context.Context) {
	obs, err := l.r.svc.Observe(ctx)
	if err != nil {
		l.r.log.Warn("cannot observe resolv.conf", "err", err)

		return
	}
	if obs.ExternalChange {
		now := l.r.now()
		if l.lastExternal.IsZero() || now.Sub(l.lastExternal) >= quietReset {
			l.delay, l.reapplies = baseDelay, 0
		}
		l.lastExternal = now
	}
	l.decide(obs)
}

func (l *loop) reapply(ctx context.Context) {
	obs, err := l.r.svc.Reapply(ctx)
	if err != nil {
		l.r.log.Warn("reapply failed, will retry", "err", err, "next_in", l.delay)
		l.schedule()

		return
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
		l.schedule()
	case l.r.cfg.Policy == PolicyEnforce && obs.Desired.Generation > 0 && drifted(obs):
		l.schedule()
	case drifted(obs) && obs.ExternalChange:
		l.r.log.Info("resolv.conf drifted from desired, reporting only",
			"status", obs.Status, "reason", obs.Reason, "policy", l.r.cfg.Policy)
	}
}

// schedule arms the retry timer with the current delay, then doubles it.
func (l *loop) schedule() {
	if l.pending {
		return
	}
	l.pending = true
	l.retry.Reset(l.delay)
	l.reapplies++
	if l.reapplies > 1 {
		l.r.log.Warn("resolv.conf keeps drifting, backing off", "reapplies", l.reapplies,
			"next_in", l.delay, "hint", culprits)
	}
	l.delay = min(factor*l.delay, maxDelay)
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
