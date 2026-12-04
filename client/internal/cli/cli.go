package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

// Exit codes: 1 for a failed operation, 2 for a usage error found before
// calling the server.
const (
	ExitOK    = 0
	ExitError = 1
	ExitUsage = 2
)

const (
	defaultSocket  = "/run/dnsmgr/grpc.sock"
	defaultTimeout = 5 * time.Second
	columnPadding  = 2
)

var (
	errNoAddress = errors.New("at least one address is required")
	errNotIP     = errors.New("not an IP address")
	errOutput    = errors.New("unknown output format, use table or json")
)

var errTimeout = errors.New("--timeout must be positive")

// Dial connects to target ("unix:///path" or "host:port").
type Dial func(target string) (*grpc.ClientConn, error)

// GRPCDial is the production Dial.
func GRPCDial(target string) (*grpc.ClientConn, error) {
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", target, err)
	}

	return conn, nil
}

// opError is a failure after the arguments were accepted: exit code 1.
type opError struct{ err error }

func (e *opError) Error() string { return e.err.Error() }
func (e *opError) Unwrap() error { return e.err }

type options struct {
	socket  string
	addr    string
	timeout time.Duration
	output  string
	dial    Dial
	out     io.Writer
}

// Run executes dnsctl with args and returns the exit code.
func Run(args []string, out, errOut io.Writer, dial Dial) int {
	o := &options{dial: dial, out: out}
	root := &cobra.Command{
		Use:           "dnsctl",
		Short:         "Manage the DNS servers of resolv.conf through dnsmgrd",
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().StringVar(&o.socket, "socket", defaultSocket, "dnsmgrd unix socket")
	root.PersistentFlags().StringVar(
		&o.addr,
		"addr",
		"",
		"dnsmgrd TCP address host:port (instead of --socket)",
	)
	root.PersistentFlags().DurationVar(&o.timeout, "timeout", defaultTimeout, "request timeout")
	root.PersistentFlags().StringVarP(
		&o.output,
		"output",
		"o",
		"table",
		"output format: table or json",
	)
	root.MarkFlagsMutuallyExclusive("socket", "addr")

	list := &cobra.Command{
		Use:   "list",
		Short: "Show desired and applied servers and the sync status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return o.call(cmd.Context(), func(
				ctx context.Context,
				c *dnsclient.Client,
			) (dnsclient.State, error) {
				return c.List(ctx)
			})
		},
	}
	add := &cobra.Command{
		Use:   "add ADDRESS...",
		Short: "Append DNS servers, in the given order",
		Args:  addresses,
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.call(cmd.Context(), func(
				ctx context.Context,
				c *dnsclient.Client,
			) (dnsclient.State, error) {
				return c.Add(ctx, args)
			})
		},
	}
	remove := &cobra.Command{
		Use:   "remove ADDRESS...",
		Short: "Remove DNS servers",
		Args:  addresses,
		RunE: func(cmd *cobra.Command, args []string) error {
			return o.call(cmd.Context(), func(
				ctx context.Context,
				c *dnsclient.Client,
			) (dnsclient.State, error) {
				return c.Remove(ctx, args)
			})
		},
	}
	root.AddCommand(list, add, remove)
	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(errOut)

	err := root.ExecuteContext(context.Background())
	if err == nil {
		return ExitOK
	}

	_, _ = fmt.Fprintln(errOut, "dnsctl:", message(err))
	if _, ok := errors.AsType[*opError](err); ok {
		return ExitError
	}

	return ExitUsage
}

func addresses(_ *cobra.Command, args []string) error {
	if len(args) == 0 {
		return errNoAddress
	}

	for _, a := range args {
		if _, err := netip.ParseAddr(a); err != nil {
			return fmt.Errorf("%q: %w", a, errNotIP)
		}
	}

	return nil
}

type operation func(context.Context, *dnsclient.Client) (dnsclient.State, error)

func (o *options) call(ctx context.Context, do operation) error {
	if o.output != "table" && o.output != "json" {
		return fmt.Errorf("%q: %w", o.output, errOutput)
	}

	if o.timeout <= 0 {
		return errTimeout
	}

	target := Target(o.socket, o.addr)

	conn, err := o.dial(target)
	if err != nil {
		return &opError{err}
	}

	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	st, err := do(ctx, dnsclient.New(conn))
	if err != nil {
		return &opError{fmt.Errorf("%s: %w", target, err)}
	}

	if o.output == "json" {
		enc := json.NewEncoder(o.out)
		enc.SetIndent("", "  ")

		if err := enc.Encode(st); err != nil {
			return &opError{fmt.Errorf("write output: %w", err)}
		}

		return nil
	}

	return printTable(o.out, st)
}

// Target is the gRPC target: "unix:<path>" works for relative and absolute
// paths ("unix://" would read a relative path's first part as authority).
func Target(socket, addr string) string {
	if addr != "" {
		return addr
	}

	return "unix:" + socket
}

func printTable(w io.Writer, st dnsclient.State) error {
	tw := tabwriter.NewWriter(w, 0, 0, columnPadding, ' ', 0)
	_, _ = fmt.Fprintf(tw, "Status:\t%s\n", st.Status)
	_, _ = fmt.Fprintf(tw, "Generation:\t%d\n", st.Generation)
	_, _ = fmt.Fprintf(tw, "Desired:\t%s\n", servers(st.Desired))

	_, _ = fmt.Fprintf(tw, "Applied:\t%s\n", servers(st.Applied))
	if !st.LastExternalChangeAt.IsZero() {
		_, _ = fmt.Fprintf(
			tw,
			"External change:\t%s\n",
			st.LastExternalChangeAt.UTC().Format(time.RFC3339),
		)
	}

	if err := tw.Flush(); err != nil {
		return &opError{fmt.Errorf("write output: %w", err)}
	}

	switch st.Status {
	case dnsclient.StatusDrifted:
		_, _ = fmt.Fprintf(w, "\nWARNING: resolv.conf differs from desired: %s\n", st.StatusReason)
		if !st.LastExternalChangeAt.IsZero() {
			_, _ = fmt.Fprintf(
				w,
				"         changed externally at %s\n",
				st.LastExternalChangeAt.UTC().Format(time.RFC3339),
			)
		}
	case dnsclient.StatusUnmanaged:
		_, _ = fmt.Fprintf(w, "\nNOTE: %s; dnsmgr does not write it.\n", st.StatusReason)
	case dnsclient.StatusUnknown:
		_, _ = fmt.Fprintf(w, "\nNOTE: %s\n", st.StatusReason)
	}

	return nil
}

func servers(s []string) string {
	if len(s) == 0 {
		return "-"
	}

	return strings.Join(s, ", ")
}

// message turns a call error into a sentence by its ErrorReason. Request
// errors keep the server's text (it names the address); server-side ones
// carry a constant server text the sentence already says.
func message(err error) string {
	e, ok := dnsclient.AsError(err)
	if !ok {
		return err.Error()
	}

	switch e.Reason {
	case "SERVER_ALREADY_EXISTS":
		return "already in the list: " + e.Message
	case "SERVER_NOT_FOUND":
		return "not in the list: " + e.Message
	case "TOO_MANY_SERVERS":
		return e.Message
	case "BACKUP_UNAVAILABLE":
		return "backup disk unavailable, nothing changed"
	case "RESOLV_CONF_UNMANAGED":
		return "resolv.conf is managed by another subsystem (symlink), dnsmgr does not write it"
	case "STATE_CORRUPTED":
		return "state copies diverged, writes are blocked until dnsmgrd restarts"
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
