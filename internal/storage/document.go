package storage

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"time"

	"github.com/yadro/dnsmgr/internal/dns"
)

const (
	schemaVersion   = 2
	maxDocumentSize = 1 << 20
	checksumPrefix  = "sha256:"
)

var (
	errTooLarge      = errors.New("document exceeds the size limit")
	errNewerSchema   = errors.New("document has a newer schema version")
	errBadSchema     = errors.New("document has an invalid schema version")
	errBadChecksum   = errors.New("checksum mismatch")
	errTrailingData  = errors.New("trailing data after the document")
	errInvalidServer = errors.New("invalid server address")
	errRead          = errors.New("read state document")
)

// Field order is the canonical checksum order: do not reorder.
type document struct {
	SchemaVersion int       `json:"schema_version"`
	Generation    uint64    `json:"generation"`
	UpdatedAt     time.Time `json:"updated_at"`
	NodeID        string    `json:"node_id"`
	Servers       []string  `json:"servers"`
	ApplyEmpty    bool      `json:"apply_empty,omitempty"`
	Checksum      string    `json:"checksum"`
}

func encode(s dns.State) ([]byte, error) {
	doc := document{
		SchemaVersion: schemaVersion,
		ApplyEmpty:    s.ApplyEmpty,
		Generation:    s.Generation,
		UpdatedAt:     s.UpdatedAt.UTC(),
		NodeID:        s.NodeID,
		Servers:       make([]string, 0, len(s.Servers)),
	}
	for _, a := range s.Servers {
		doc.Servers = append(doc.Servers, a.String())
	}

	sum, err := checksum(doc)
	if err != nil {
		return nil, err
	}

	doc.Checksum = sum

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("marshal state document: %w", err)
	}

	return append(out, '\n'), nil
}

func decode(r io.Reader) (dns.State, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxDocumentSize+1))
	if err != nil {
		return dns.State{}, fmt.Errorf("%w: %w", errRead, err)
	}

	if len(raw) > maxDocumentSize {
		return dns.State{}, errTooLarge
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	var doc document
	if err := dec.Decode(&doc); err != nil {
		return dns.State{}, fmt.Errorf("parse state document: %w", err)
	}
	// More() would accept a stray "}"; only whitespace may follow.
	if err := dec.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return dns.State{}, errTrailingData
	}

	if err := verify(doc); err != nil {
		return dns.State{}, err
	}

	return toState(doc)
}

func verify(doc document) error {
	switch {
	case doc.SchemaVersion > schemaVersion:
		return fmt.Errorf("%w: %d > %d", errNewerSchema, doc.SchemaVersion, schemaVersion)
	case doc.SchemaVersion < 1:
		return fmt.Errorf("%w: %d", errBadSchema, doc.SchemaVersion)
	}

	if doc.ApplyEmpty && (doc.SchemaVersion < 2 || len(doc.Servers) != 0 || doc.Generation == 0) {
		return fmt.Errorf("%w: apply_empty requires schema 2, a generation and no servers", errBadSchema)
	}

	want := doc.Checksum
	doc.Checksum = ""

	got, err := checksum(doc)
	if err != nil {
		return err
	}

	if got != want {
		return fmt.Errorf("%w: stored %q, computed %q", errBadChecksum, want, got)
	}

	return nil
}

func toState(doc document) (dns.State, error) {
	s := dns.State{
		Generation: doc.Generation,
		ApplyEmpty: doc.ApplyEmpty,
		NodeID:     doc.NodeID,
		UpdatedAt:  doc.UpdatedAt,
		Servers:    make([]netip.Addr, 0, len(doc.Servers)),
	}
	for _, v := range doc.Servers {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return dns.State{}, fmt.Errorf("%w %q: %w", errInvalidServer, v, err)
		}

		s.Servers = append(s.Servers, a)
	}

	return s, nil
}

// checksum covers the compact form with an empty Checksum field.
func checksum(doc document) (string, error) {
	canonical, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("marshal canonical state document: %w", err)
	}

	sum := sha256.Sum256(canonical)

	return checksumPrefix + hex.EncodeToString(sum[:]), nil
}
