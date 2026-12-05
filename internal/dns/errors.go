package dns

import "errors"

var (
	ErrNoServers           = errors.New("no servers in the request")
	ErrServerAlreadyExists = errors.New("server already exists")
	ErrServerNotFound      = errors.New("server not found")
	ErrTooManyServers      = errors.New("too many servers")
	ErrBackupUnavailable   = errors.New("backup unavailable")
	ErrResolvConfUnmanaged = errors.New("resolv.conf is managed by another subsystem")
	// ErrApply means the change is committed but writing resolv.conf failed.
	ErrApply = errors.New("apply to resolv.conf failed")
	// ErrStateCorrupted blocks writes until restart.
	ErrStateCorrupted = errors.New("state corrupted")
	// ErrPrimaryUnavailable: the write was not done, the primary could not
	// take it (unreachable, or still polling followers after a start).
	ErrPrimaryUnavailable = errors.New("primary unavailable")
	// ErrNotPrimary: the request is impossible in this node's role.
	ErrNotPrimary = errors.New("not possible in this node's role")
)
