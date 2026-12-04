package atomicwrite

import "errors"

var (
	ErrNotRegular = errors.New("target is not a regular file")
	// ErrNotDurable means the content is already replaced; only the dir fsync failed.
	ErrNotDurable = errors.New("file replaced but not durable")
)
