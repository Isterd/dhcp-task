// Package dns is the domain: desired DNS servers, sync status and use cases.
package dns

import "errors"

// Domain errors; internal/handlers/grpc maps them to API codes.
var (
	ErrServerAlreadyExists = errors.New("server already exists")
	ErrServerNotFound      = errors.New("server not found")
	ErrTooManyServers      = errors.New("too many servers")
	ErrBackupUnavailable   = errors.New("backup unavailable")
	ErrResolvConfUnmanaged = errors.New("resolv.conf is managed by another subsystem")
	// ErrApply means the change is committed but writing resolv.conf failed.
	ErrApply = errors.New("apply to resolv.conf failed")
	// ErrStateCorrupted blocks writes until restart.
	ErrStateCorrupted = errors.New("state corrupted")
)
