// Package watcher watches the directory of resolv.conf (rename-over replaces the
// inode, so a watch on the file would be lost) and signals after a debounce,
// on every rescan and on any fsnotify error.
package watcher

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

var errSourceClosed = errors.New("event source closed")

// Source delivers fsnotify events; tests use a fake.
type Source interface {
	Add(dir string) error
	Remove(dir string) error
	Events() <-chan fsnotify.Event
	Errors() <-chan error
	Close() error
}

// Config is what the watcher watches and how often.
type Config struct {
	// Path is the file; its directory is what gets watched.
	Path     string
	Debounce time.Duration
	Rescan   time.Duration
}

// Watcher turns events into "may have changed" signals.
type Watcher struct {
	cfg       Config
	dir       string
	newSource func() (Source, error)
	log       *slog.Logger
	signals   chan struct{}
}

// New returns a Watcher.
func New(cfg Config, newSource func() (Source, error), log *slog.Logger) *Watcher {
	cfg.Path = filepath.Clean(cfg.Path)

	return &Watcher{
		cfg:       cfg,
		dir:       filepath.Dir(cfg.Path),
		newSource: newSource,
		log:       log,
		signals:   make(chan struct{}, 1),
	}
}

// Signals coalesce into a channel of capacity 1, closed when Run returns.
func (w *Watcher) Signals() <-chan struct{} { return w.signals }

// Run returns nil on cancellation.
func (w *Watcher) Run(ctx context.Context) error {
	defer close(w.signals)

	src, err := w.newSource()
	if err != nil {
		return fmt.Errorf("start watching %s: %w", w.dir, err)
	}
	defer func() { _ = src.Close() }()

	l := loop{w: w, src: src}

	return l.run(ctx)
}

type loop struct {
	w        *Watcher
	src      Source
	watching bool
}

func (l *loop) run(ctx context.Context) error {
	l.install()
	// Catches whatever changed before the watch was in place.
	l.w.signal()

	debounce := time.NewTimer(l.w.cfg.Debounce)
	debounce.Stop()
	defer debounce.Stop()
	rescan := time.NewTicker(l.w.cfg.Rescan)
	defer rescan.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-l.src.Events():
			if !ok {
				return fmt.Errorf("watch %s: %w", l.w.dir, errSourceClosed)
			}
			if l.handle(ev) {
				debounce.Reset(l.w.cfg.Debounce)
			}
		case err, ok := <-l.src.Errors():
			if !ok {
				return fmt.Errorf("watch %s: %w", l.w.dir, errSourceClosed)
			}
			l.w.log.Warn("file system watch error, rescanning", "dir", l.w.dir, "err", err)
			l.w.signal()
		case <-debounce.C:
			l.w.signal()
		case <-rescan.C:
			l.install()
			l.w.signal()
		}
	}
}

func (l *loop) handle(ev fsnotify.Event) bool {
	name := filepath.Clean(ev.Name)
	if name == l.w.dir && ev.Has(fsnotify.Remove|fsnotify.Rename) {
		l.w.log.Warn("watched directory is gone, will retry on rescan", "dir", l.w.dir)
		_ = l.src.Remove(l.w.dir) // the backend may already have dropped it
		l.watching = false

		return true
	}

	return name == l.w.cfg.Path
}

// install runs on every rescan: fsnotify drops a watch silently on
// IN_IGNORED or IN_UNMOUNT, and Add on a watched path is harmless.
func (l *loop) install() {
	if err := l.src.Add(l.w.dir); err != nil {
		if l.watching {
			l.w.log.Warn("lost the directory watch, will retry on rescan", "dir", l.w.dir, "err", err)
		} else {
			l.w.log.Warn("cannot watch directory, will retry on rescan", "dir", l.w.dir, "err", err)
		}
		l.watching = false

		return
	}
	if !l.watching {
		l.w.log.Debug("watching directory", "dir", l.w.dir)
	}
	l.watching = true
}

func (w *Watcher) signal() {
	select {
	case w.signals <- struct{}{}:
	default:
	}
}
