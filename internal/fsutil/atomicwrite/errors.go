package atomicwrite

import "errors"

var (
	// ErrNotRegular means the target exists but is not a regular file (a symlink,
	// a directory). Replace refuses to turn it into one.
	ErrNotRegular = errors.New("target is not a regular file")
	// ErrNotDurable means the new content is in place, but the directory fsync
	// failed, so the change may be lost on power loss. The caller must treat
	// the write as done, not as "nothing changed".
	ErrNotDurable = errors.New("file replaced but not durable")
)
