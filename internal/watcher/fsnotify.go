package watcher

import (
	"fmt"

	"github.com/fsnotify/fsnotify"
)

// FSNotify is a Source backed by fsnotify.
type FSNotify struct {
	w *fsnotify.Watcher
}

var _ Source = (*FSNotify)(nil)

// NewFSNotify starts an fsnotify watcher. Its signature matches what New
// expects, after conversion to func() (Source, error).
func NewFSNotify() (*FSNotify, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}

	return &FSNotify{w: w}, nil
}

// Add watches dir.
func (s *FSNotify) Add(dir string) error {
	if err := s.w.Add(dir); err != nil {
		return fmt.Errorf("watch %s: %w", dir, err)
	}

	return nil
}

// Remove stops watching dir.
func (s *FSNotify) Remove(dir string) error {
	if err := s.w.Remove(dir); err != nil {
		return fmt.Errorf("unwatch %s: %w", dir, err)
	}

	return nil
}

// Events returns the event channel.
func (s *FSNotify) Events() <-chan fsnotify.Event { return s.w.Events }

// Errors returns the error channel; fsnotify.ErrEventOverflow arrives here.
func (s *FSNotify) Errors() <-chan error { return s.w.Errors }

// Close stops the watcher and closes both channels.
func (s *FSNotify) Close() error {
	if err := s.w.Close(); err != nil {
		return fmt.Errorf("close fsnotify watcher: %w", err)
	}

	return nil
}
