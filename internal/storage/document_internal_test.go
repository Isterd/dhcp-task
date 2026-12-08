package storage

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
)

func sampleState() dns.State {
	return dns.State{
		Servers: []netip.Addr{
			netip.MustParseAddr("10.0.0.53"),
			netip.MustParseAddr("2001:db8::53"),
			netip.MustParseAddr("fe80::1%eth0"),
		},
		Generation: 42,
		NodeID:     "ctrl-a",
		UpdatedAt:  time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC),
	}
}

// Encode and decode round-trip, IPv6 zones included.
func TestDocument_roundTrip(t *testing.T) {
	t.Parallel()

	data, err := encode(sampleState())
	require.NoError(t, err)

	got, err := decode(bytes.NewReader(data))

	require.NoError(t, err)
	assert.Equal(t, sampleState(), got)
	assert.Contains(t, string(data), `"schema_version": 2`)
	assert.Contains(t, string(data), `"checksum": "sha256:`)
}

// Every kind of damaged document is rejected with a reason.
func TestDocument_decodeRejects(t *testing.T) {
	t.Parallel()

	valid, err := encode(sampleState())
	require.NoError(t, err)

	doc := string(valid)
	schema := func(v string) string {
		return strings.Replace(doc, `"schema_version": 2`, `"schema_version": `+v, 1)
	}

	tests := []struct {
		name string
		data string
		want error
	}{
		{name: "checksum", data: strings.Replace(
			doc,
			`"generation": 42`,
			`"generation": 43`,
			1,
		), want: errBadChecksum},
		{name: "newer_schema", data: schema("3"), want: errNewerSchema},
		{name: "zero_schema", data: schema("0"), want: errBadSchema},
		{name: "trailing", data: doc + "{}", want: errTrailingData},
		{name: "trailing_brace", data: doc + "}", want: errTrailingData},
		{name: "too_large", data: doc + strings.Repeat(" ", maxDocumentSize), want: errTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := decode(strings.NewReader(tt.data))
			require.ErrorIs(t, err, tt.want)
		})
	}

	for name, data := range map[string]string{
		"empty":         "",
		"truncated":     doc[:len(doc)/2],
		"garbage":       "\x00\x01not json",
		"unknown_field": strings.Replace(doc, `"node_id"`, `"extra": 1, "node_id"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := decode(strings.NewReader(data))
			require.Error(t, err)
		})
	}
}

// A document whose server list was tampered with consistently (valid
// checksum) but holds a non-address is still rejected.
func TestDocument_invalidServer(t *testing.T) {
	t.Parallel()

	doc := document{SchemaVersion: schemaVersion, Generation: 1, Servers: []string{"not-an-ip"}}
	sum, err := checksum(doc)
	require.NoError(t, err)

	doc.Checksum = sum

	err = verify(doc)
	require.NoError(t, err)
	_, err = toState(doc)
	require.ErrorIs(t, err, errInvalidServer)
}

// Decode never panics and accepts only what it can re-encode.
func FuzzDecode(f *testing.F) {
	valid, err := encode(sampleState())
	require.NoError(f, err)
	f.Add(valid)
	f.Add([]byte("{}"))
	f.Add([]byte(""))

	f.Fuzz(func(t *testing.T, data []byte) {
		st, err := decode(bytes.NewReader(data))
		if err != nil {
			return
		}

		again, err := encode(st)
		require.NoError(t, err)
		st2, err := decode(bytes.NewReader(again))
		require.NoError(t, err)
		assert.Equal(t, st.Generation, st2.Generation)
		assert.Equal(t, st.Servers, st2.Servers)
	})
}

func TestDocument_emptyIntent(t *testing.T) {
	t.Parallel()

	st := dns.State{Generation: 2, Servers: []netip.Addr{}, ApplyEmpty: true}
	data, err := encode(st)
	require.NoError(t, err)
	got, err := decode(bytes.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, st, got)
}

// Schema 1 never recorded a clear intent. Its existing checksum stays valid.
func TestDocument_legacy(t *testing.T) {
	t.Parallel()

	doc := document{SchemaVersion: 1, Generation: 2, Servers: []string{}}
	sum, err := checksum(doc)
	require.NoError(t, err)

	doc.Checksum = sum
	raw, err := json.Marshal(doc)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "apply_empty")
	got, err := decode(bytes.NewReader(raw))
	require.NoError(t, err)
	assert.False(t, got.ApplyEmpty)
	assert.Equal(t, uint64(2), got.Generation)
}
