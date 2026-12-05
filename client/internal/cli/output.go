package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

const (
	outputTable   = "table"
	outputJSON    = "json"
	columnPadding = 2
)

func (o *options) print(st dnsclient.State) error {
	if o.output == outputJSON {
		return printJSON(o.out, st)
	}

	return printTable(o.out, st)
}

func printJSON(w io.Writer, st dnsclient.State) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")

	if err := enc.Encode(st); err != nil {
		return &opError{fmt.Errorf("write output: %w", err)}
	}

	return nil
}

func printTable(w io.Writer, st dnsclient.State) error {
	if len(st.Nodes) > 0 {
		if err := printNodes(w, st.Nodes); err != nil {
			return err
		}
	}

	tw := tabwriter.NewWriter(w, 0, 0, columnPadding, ' ', 0)

	_, _ = fmt.Fprintf(tw, "Status:\t%s\n", st.Status)
	_, _ = fmt.Fprintf(tw, "Generation:\t%d\n", st.Generation)
	_, _ = fmt.Fprintf(tw, "Desired:\t%s\n", servers(st.Desired))
	_, _ = fmt.Fprintf(tw, "Applied:\t%s\n", servers(st.Applied))

	if !st.LastExternalChangeAt.IsZero() {
		_, _ = fmt.Fprintf(tw, "External change:\t%s\n", formatTime(st.LastExternalChangeAt))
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
				formatTime(st.LastExternalChangeAt),
			)
		}
	case dnsclient.StatusUnmanaged:
		_, _ = fmt.Fprintf(w, "\nNOTE: %s; dnsmgr does not write it.\n", st.StatusReason)
	case dnsclient.StatusUnknown:
		_, _ = fmt.Fprintf(w, "\nNOTE: %s\n", st.StatusReason)
	}

	return nil
}

// printNodes heads the list in a cluster; below it the answering node's
// own desired and applied, as on a single node.
func printNodes(w io.Writer, nodes []dnsclient.Node) error {
	tw := tabwriter.NewWriter(w, 0, 0, columnPadding, ' ', 0)

	_, _ = fmt.Fprintln(tw, "NODE\tROLE\tREACHABLE\tGENERATION\tSTATUS")

	for _, n := range nodes {
		gen := "-"
		status := "-"
		reachable := "no"

		if n.Reachable {
			reachable = "yes"
		}

		if n.State != nil {
			gen = strconv.FormatUint(n.State.Generation, 10)
			status = n.State.Status
		}

		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", n.NodeID, n.Role, reachable, gen, status)
	}

	if err := tw.Flush(); err != nil {
		return &opError{fmt.Errorf("write output: %w", err)}
	}

	_, _ = fmt.Fprintln(w)

	return nil
}

func servers(s []string) string {
	if len(s) == 0 {
		return "-"
	}

	return strings.Join(s, ", ")
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
