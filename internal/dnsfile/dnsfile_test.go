package dnsfile_test

import (
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/dnsfile"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/resolvfile"
)

func newFile(t *testing.T) (dnsfile.File, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "resolv.conf")
	rf, err := resolvfile.New(path, resolvfile.ModeAuto, atomicwrite.OS{}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return dnsfile.New(rf), path
}

// REQ-2, REQ-3: missing file and the fingerprint the service compares.
func TestFile_Read(t *testing.T) {
	t.Parallel()
	f, path := newFile(t)

	snap, err := f.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, dns.Absent, snap.Fingerprint)
	assert.Equal(t, dns.Absent, string(resolvfile.Absent))

	require.NoError(t, os.WriteFile(path, []byte("nameserver 10.0.0.1\nnameserver foo\n"), 0o600))
	snap, err = f.Read(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("10.0.0.1")}, snap.Nameservers)
	assert.Equal(t, []string{`line 2 nameserver "foo": not an IP address`}, snap.Malformed)
	assert.Equal(t, string(resolvfile.Of([]byte("nameserver 10.0.0.1\nnameserver foo\n"))), snap.Fingerprint)
}

// REQ-7, REQ-9: apply replaces only the nameserver block; a symlink is
// reported as unmanaged.
func TestFile_Apply(t *testing.T) {
	t.Parallel()
	f, path := newFile(t)
	require.NoError(t, os.WriteFile(path, []byte("search a\nnameserver 10.0.0.1\n"), 0o600))
	snap, err := f.Read(t.Context())
	require.NoError(t, err)

	_, err = f.Apply(t.Context(), snap, []netip.Addr{netip.MustParseAddr("10.0.0.2")})
	require.NoError(t, err)
	b, err := os.ReadFile(path) //nolint:gosec // test file
	require.NoError(t, err)
	assert.Equal(t, "search a\nnameserver 10.0.0.2\n", string(b))

	require.NoError(t, os.Remove(path))
	require.NoError(t, os.Symlink(filepath.Join(filepath.Dir(path), "stub"), path))
	_, err = f.Apply(t.Context(), dns.FileSnapshot{}, nil)
	require.ErrorIs(t, err, dns.ErrResolvConfUnmanaged)
}
