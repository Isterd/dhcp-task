// Package watchertest reproduces how DHCP clients rewrite resolv.conf, for
// watcher, reconciler and service tests. Keep it in sync with the mode table
// of the dhcp-simulator skill: when a mode changes, change both in one
// commit.
//
// Writers (Rename, InPlace, InPlacePartial, DeleteCreate, Symlink) are the
// write styles; NoDNS and WipeDNS are content transformations to combine
// with any writer. All of them work only on paths under t.TempDir().
package watchertest

import (
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/resolvconf"
)

// filePerm is the usual mode of resolv.conf: resolvers in unprivileged
// processes must read it.
const filePerm = 0o644

// Content renders a resolv.conf with a search line and the given servers.
func Content(t *testing.T, servers ...string) []byte {
	t.Helper()
	addrs := make([]netip.Addr, 0, len(servers))
	for _, s := range servers {
		a, err := netip.ParseAddr(s)
		require.NoError(t, err)
		addrs = append(addrs, a)
	}

	return withNameservers(t, []byte("search example.com\n"), addrs)
}

// Rename models upstream ISC dhclient-script: write a new file next to the
// target and mv -f it over (new inode).
func Rename(t *testing.T, path string, content []byte) {
	t.Helper()
	tmp := path + ".dhclient-new"
	require.NoError(t, os.WriteFile(tmp, content, filePerm))
	require.NoError(t, os.Rename(tmp, path))
}

// InPlace models Debian dhclient-script: cat new > target (same inode,
// truncate then write).
func InPlace(t *testing.T, path string, content []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, content, filePerm))
}

// InPlacePartial models a slow in-place writer: it truncates the file,
// writes content[:split], waits for pause, then writes the rest. The test
// controls the pause through the channel; no timing is involved.
func InPlacePartial(t *testing.T, path string, content []byte, split int, pause <-chan struct{}) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, filePerm) //nolint:gosec // test path
	require.NoError(t, err)
	defer func() { require.NoError(t, f.Close()) }()

	_, err = f.Write(content[:split])
	require.NoError(t, err)
	<-pause
	_, err = f.Write(content[split:])
	require.NoError(t, err)
}

// DeleteCreate models a naive script: rm, then create the file anew.
func DeleteCreate(t *testing.T, path string, content []byte) {
	t.Helper()
	require.NoError(t, os.Remove(path))
	require.NoError(t, os.WriteFile(path, content, filePerm))
}

// Symlink models systemd-resolved or resolvconf taking over: content goes
// to target and path becomes a symlink to it (ln -sfn, atomically).
func Symlink(t *testing.T, path, target string, content []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(target, content, filePerm))
	tmp := filepath.Join(filepath.Dir(path), ".symlink-new")
	require.NoError(t, os.Symlink(target, tmp))
	require.NoError(t, os.Rename(tmp, path))
}

// NoDNS models a lease with a domain but no DNS servers: the search line is
// rewritten and the old nameservers are kept.
func NoDNS(t *testing.T, content []byte) []byte {
	t.Helper()
	f, err := resolvconf.Parse(content)
	require.NoError(t, err)

	return withNameservers(t, []byte("search corp.example\n"), f.Nameservers())
}

// WipeDNS models a client that writes the file without nameserver lines.
func WipeDNS(t *testing.T, content []byte) []byte {
	t.Helper()

	return withNameservers(t, content, nil)
}

func withNameservers(t *testing.T, base []byte, addrs []netip.Addr) []byte {
	t.Helper()
	f, err := resolvconf.Parse(base)
	require.NoError(t, err)

	return f.WithNameservers(addrs).Render()
}
