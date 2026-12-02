package resolvconf_test

import (
	"bytes"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/resolvconf"
)

var update = flag.Bool("update", false, "update golden files")

// goldenServers is what WithNameservers puts into every golden case.
var goldenServers = []netip.Addr{netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::53")}

func cases(t *testing.T) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join("testdata", "*.conf"))
	require.NoError(t, err)
	require.NotEmpty(t, m)

	return m
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // reads committed testdata
	require.NoError(t, err)

	return b
}

func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o600))

		return
	}
	assert.Equal(t, string(readFile(t, path)), string(got), "golden %s (rerun with -update)", path)
}

// describe dumps what the parser understood, one fact per line.
func describe(f *resolvconf.File) []byte {
	var b bytes.Buffer
	for _, a := range f.Nameservers() {
		fmt.Fprintf(&b, "nameserver %s\n", a)
	}
	for _, m := range f.Malformed() {
		fmt.Fprintf(&b, "malformed line %d %q: %s\n", m.Line, m.Value, m.Reason)
	}

	return b.Bytes()
}

// REQ-7, REQ-2: parsing is lossless and finds exactly the nameservers
// glibc would use; malformed values are reported, not fatal.
func TestParse_golden(t *testing.T) {
	t.Parallel()
	for _, in := range cases(t) {
		name := strings.TrimSuffix(filepath.Base(in), ".conf")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := readFile(t, in)

			f, err := resolvconf.Parse(src)

			require.NoError(t, err)
			assert.Equal(t, src, f.Render(), "Render(Parse(x)) must equal x")
			golden(t, filepath.Join("testdata", name+".parse.golden"), describe(f))
		})
	}
}

// REQ-7: only the nameserver block changes; every other byte is kept.
func TestWithNameservers_golden(t *testing.T) {
	t.Parallel()
	for _, in := range cases(t) {
		name := strings.TrimSuffix(filepath.Base(in), ".conf")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, err := resolvconf.Parse(readFile(t, in))
			require.NoError(t, err)

			out := f.WithNameservers(goldenServers)

			assert.Equal(t, goldenServers, out.Nameservers())
			assert.Empty(t, out.Malformed())
			golden(t, filepath.Join("testdata", name+".with.golden"), out.Render())
		})
	}
}

// REQ-7: WithNameservers does not modify the receiver.
func TestWithNameservers_immutable(t *testing.T) {
	t.Parallel()
	src := []byte("search a\noptions rotate")
	f, err := resolvconf.Parse(src)
	require.NoError(t, err)

	_ = f.WithNameservers(goldenServers)

	assert.Equal(t, src, f.Render())
}

// REQ-7: an empty list removes every nameserver line.
func TestWithNameservers_empty(t *testing.T) {
	t.Parallel()
	f, err := resolvconf.Parse([]byte("nameserver 10.0.0.1\nsearch a\nnameserver bad\n"))
	require.NoError(t, err)

	assert.Equal(t, "search a\n", string(f.WithNameservers(nil).Render()))
}

func TestParse_tooLarge(t *testing.T) {
	t.Parallel()
	_, err := resolvconf.Parse(make([]byte, resolvconf.MaxSize+1))

	require.ErrorIs(t, err, resolvconf.ErrTooLarge)
}

// nonNameserver returns the lines that are not nameserver directives,
// without their final "\n" (appending may add one to the last line).
func nonNameserver(t *testing.T, b []byte) []string {
	t.Helper()
	var out []string
	for _, l := range strings.SplitAfter(string(b), "\n") {
		if l == "" {
			continue
		}
		f, err := resolvconf.Parse([]byte(l))
		require.NoError(t, err)
		if len(f.Nameservers()) == 0 && len(f.Malformed()) == 0 {
			out = append(out, strings.TrimSuffix(l, "\n"))
		}
	}

	return out
}

// REQ-7: go-testing §8 invariants: no panic, lossless round trip, and
// applying servers yields exactly those servers with every other line kept
// in order.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"nameserver 1.1.1.1\n", "search a\r\nnameserver ::1\r\n", "nameserver x", ""} {
		f.Add([]byte(s))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := resolvconf.Parse(data)
		require.NoError(t, err)
		require.Equal(t, data, file.Render())

		out := file.WithNameservers(goldenServers)
		again, err := resolvconf.Parse(out.Render())
		require.NoError(t, err)
		require.Equal(t, goldenServers, again.Nameservers())
		require.Empty(t, again.Malformed())
		require.Equal(t, nonNameserver(t, data), nonNameserver(t, out.Render()))
	})
}
