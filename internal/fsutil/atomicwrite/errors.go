// Package atomicwrite replaces files durably: temp file, fsync, rename, dir fsync.
package atomicwrite

import "errors"

// Errors of Replace and WriteInPlace.
var (
	ErrNotRegular = errors.New("target is not a regular file")
	// ErrNotDurable means the content is already replaced; only the dir fsync failed.
	ErrNotDurable = errors.New("file replaced but not durable")
)
