package dnsfile

import (
	"context"
	"errors"
	"fmt"
	"net/netip"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/resolvconf"
	"github.com/yadro/dnsmgr/internal/resolvfile"
)

// File adapts resolvfile and resolvconf to dns.ResolvFile.
type File struct {
	f *resolvfile.File
}

var _ dns.ResolvFile = File{}

// New wraps f.
func New(f *resolvfile.File) File { return File{f: f} }

// Read implements dns.ResolvFile.
func (a File) Read(ctx context.Context) (dns.FileSnapshot, error) {
	snap, err := a.f.Read(ctx)
	if err != nil {
		// Keep the link flag: an unreadable link target is still not ours.
		return dns.FileSnapshot{Symlink: snap.Symlink, Target: snap.Target}, fmt.Errorf(
			"read resolv.conf: %w",
			err,
		)
	}

	out := dns.FileSnapshot{
		Exists:      snap.Exists,
		Symlink:     snap.Symlink,
		Target:      snap.Target,
		Content:     snap.Content,
		Fingerprint: string(snap.Fingerprint),
	}
	if !snap.Exists {
		return out, nil
	}

	parsed, err := resolvconf.Parse(snap.Content)
	if err != nil {
		return dns.FileSnapshot{}, fmt.Errorf("parse resolv.conf: %w", err)
	}

	out.Nameservers = parsed.Nameservers()
	for _, m := range parsed.Malformed() {
		out.Malformed = append(
			out.Malformed,
			fmt.Sprintf("line %d nameserver %q: %s", m.Line, m.Value, m.Reason),
		)
	}

	return out, nil
}

// Apply implements dns.ResolvFile.
func (a File) Apply(
	ctx context.Context,
	base dns.FileSnapshot,
	servers []netip.Addr,
) (string, error) {
	parsed, err := resolvconf.Parse(base.Content)
	if err != nil {
		return "", fmt.Errorf("parse resolv.conf: %w", err)
	}

	fp, err := a.f.Apply(ctx, parsed.WithNameservers(servers).Render())
	if errors.Is(err, resolvfile.ErrSymlink) {
		return "", fmt.Errorf("%w: %w", dns.ErrResolvConfUnmanaged, err)
	}

	if err != nil {
		return "", fmt.Errorf("apply resolv.conf: %w", err)
	}

	return string(fp), nil
}
