package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"

	"github.com/spf13/cobra"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

const (
	defaultSocket  = "/run/dnsmgr/grpc.sock"
	defaultTimeout = 5 * time.Second
)

type Conn interface {
	grpc.ClientConnInterface
	Close() error
}

// Dial connects to target ("unix:///path" or "host:port").
type Dial func(target string) (Conn, error)

//nolint:ireturn // Dial returns Conn so that tests can plug in an in-memory conn
func GRPCDial(target string) (Conn, error) {
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", target, err)
	}

	return conn, nil
}

type options struct {
	socket  string
	addr    string
	timeout time.Duration
	output  string
	dial    Dial
	out     io.Writer
}

func Run(args []string, out, errOut io.Writer, dial Dial) int {
	o := &options{
		dial: dial,
		out:  out,
	}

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

	root.AddCommand(
		newListCmd(o),
		newAddCmd(o),
		newRemoveCmd(o),
	)

	root.SetArgs(args)
	root.SetOut(out)
	root.SetErr(errOut)

	err := root.ExecuteContext(context.Background())
	if err == nil {
		return ExitOK
	}

	_, _ = fmt.Fprintln(errOut, "dnsctl:", message(err))

	return exitCode(err)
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
	if o.output != outputTable && o.output != outputJSON {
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

	return o.print(st)
}

// Target is the gRPC target: "unix:<path>" works for relative and absolute
// paths ("unix://" would read a relative path's first part as authority).
func Target(socket, addr string) string {
	if addr != "" {
		return addr
	}

	return "unix:" + socket
}

// exitCode is 1 for a failure after the arguments were accepted, 2 for a
// usage error found before calling the server.
func exitCode(err error) int {
	if _, ok := errors.AsType[*opError](err); ok {
		return ExitError
	}

	return ExitUsage
}
