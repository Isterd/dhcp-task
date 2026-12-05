package cli

import (
	"errors"
	"fmt"

	"google.golang.org/grpc/codes"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

var (
	errNoAddress = errors.New("at least one address is required")
	errNotIP     = errors.New("not an IP address")
	errOutput    = errors.New("unknown output format, use table or json")
	errTimeout   = errors.New("--timeout must be positive")
)

// opError is a failure after the arguments were accepted: exit code 1.
type opError struct{ err error }

func (e *opError) Error() string { return e.err.Error() }
func (e *opError) Unwrap() error { return e.err }

// message turns a call error into a sentence by its ErrorReason. Request
// errors keep the server's text (it names the address); server-side ones
// carry a constant server text the sentence already says.
func message(err error) string {
	e, ok := dnsclient.AsError(err)
	if !ok {
		return err.Error()
	}

	if m, ok := fixedMessage(e.Reason); ok {
		return m
	}

	switch e.Reason {
	case "SERVER_ALREADY_EXISTS":
		return "already in the list: " + e.Message
	case "SERVER_NOT_FOUND":
		return "not in the list: " + e.Message
	case "TOO_MANY_SERVERS":
		return e.Message
	case "APPLY_FAILED":
		return fmt.Sprintf(
			"saved (generation %d), but not applied to resolv.conf; dnsmgrd will retry",
			e.Generation,
		)
	}

	return byCode(e)
}

func byCode(e *dnsclient.Error) string {
	switch {
	case e.Code == codes.InvalidArgument && e.Field != "":
		return fmt.Sprintf("invalid %s: %s", e.Field, e.Message)
	case e.Code == codes.Unavailable:
		return "dnsmgrd is not reachable: " + e.Message
	case e.Code == codes.DeadlineExceeded:
		return "no answer in time; a write may still have been applied, check with dnsctl list"
	}

	return e.Message
}

// fixedMessage covers the reasons whose sentence does not depend on the call.
func fixedMessage(reason string) (string, bool) {
	switch reason {
	case "BACKUP_UNAVAILABLE":
		return "backup disk unavailable, nothing changed", true
	case "RESOLV_CONF_UNMANAGED":
		return "resolv.conf is managed by another subsystem (symlink), dnsmgr does not write it", true
	case "STATE_CORRUPTED":
		return "state copies diverged, writes are blocked until dnsmgrd restarts", true
	case "PRIMARY_UNAVAILABLE":
		return "the cluster primary cannot take the write now; check dnsctl list before retrying", true
	case "NOT_PRIMARY":
		return "not possible in this node's cluster role; check cluster.role on both nodes", true
	}

	return "", false
}
