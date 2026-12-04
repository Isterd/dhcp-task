package watcher

import (
	"fmt"

	"github.com/fsnotify/fsnotify"
)

type FSNotify struct {
	w *fsnotify.Watcher
}

var _ Source = (*FSNotify)(nil)

func NewFSNotify() (*FSNotify, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("create fsnotify watcher: %w", err)
	}

	return &FSNotify{w: w}, nil
}

func (s *FSNotify) Add(dir string) error {
	if err := s.w.Add(dir); err != nil {
		return fmt.Errorf("watch %s: %w", dir, err)
	}

	return nil
}

func (s *FSNotify) Remove(dir string) error {
	if err := s.w.Remove(dir); err != nil {
		return fmt.Errorf("unwatch %s: %w", dir, err)
	}

	return nil
}

func (s *FSNotify) Events() <-chan fsnotify.Event { return s.w.Events }

func (s *FSNotify) Errors() <-chan error { return s.w.Errors }

func (s *FSNotify) Close() error {
	if err := s.w.Close(); err != nil {
		return fmt.Errorf("close fsnotify watcher: %w", err)
	}

	return nil
}
