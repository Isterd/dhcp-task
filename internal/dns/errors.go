package dns

import "errors"

// Domain errors. Transport layers map them to API codes in one place
// (internal/handlers/grpc); match them with errors.Is.
var (
	// ErrServerAlreadyExists: an address is already in desired or repeated in
	// the request.
	ErrServerAlreadyExists = errors.New("server already exists")
	// ErrServerNotFound: an address to remove is not in desired.
	ErrServerNotFound = errors.New("server not found")
	// ErrTooManyServers: the resulting list would exceed max_servers.
	ErrTooManyServers = errors.New("too many servers")
	// ErrBackupUnavailable: the backup copy cannot be written; the change was
	// rejected or rolled back by a compensating write.
	ErrBackupUnavailable = errors.New("backup unavailable")
	// ErrResolvConfUnmanaged: resolv.conf is a symlink owned by another
	// subsystem; the service does not write it.
	ErrResolvConfUnmanaged = errors.New("resolv.conf is managed by another subsystem")
	// ErrApply: the change is committed but writing resolv.conf failed.
	ErrApply = errors.New("apply to resolv.conf failed")
	// ErrStateCorrupted: the copies diverged and could not be reconciled;
	// writes are blocked until restart.
	ErrStateCorrupted = errors.New("state corrupted")
)
