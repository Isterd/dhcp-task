package resolvconf

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
)

// MaxSize bounds the input; a larger resolv.conf is not a configuration.
const MaxSize = 1 << 20

// ErrTooLarge is returned by Parse for input over MaxSize.
var ErrTooLarge = errors.New("resolv.conf exceeds the size limit")

// Reasons a nameserver line is malformed.
const (
	ReasonNoAddress      = "no address"
	ReasonCarriageReturn = "carriage return in value (CRLF line), glibc ignores it"
	ReasonNotAnAddress   = "not an IP address"
)

const keyword = "nameserver"

// Malformed describes a nameserver line that resolvers ignore.
type Malformed struct {
	// Line is the 1-based line number.
	Line int
	// Value is the raw value after the keyword.
	Value string
	// Reason is one of the Reason* constants.
	Reason string
}

// File is a parsed resolv.conf. It is immutable: WithNameservers returns a
// new File.
type File struct {
	lines []line
}

type line struct {
	// text is the line's bytes including its "\n", if any.
	text []byte
	// nameserver: the line is a nameserver directive (valid or not).
	nameserver bool
	addr       netip.Addr
	// value and reason are set for a malformed nameserver line.
	value  string
	reason string
}

// Parse splits b into lines and interprets the nameserver lines. It fails
// only for input over MaxSize.
func Parse(b []byte) (*File, error) {
	if len(b) > MaxSize {
		return nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, len(b))
	}

	f := &File{}
	for rest := b; len(rest) > 0; {
		n := bytes.IndexByte(rest, '\n') + 1
		if n == 0 {
			n = len(rest)
		}
		f.lines = append(f.lines, parseLine(bytes.Clone(rest[:n])))
		rest = rest[n:]
	}

	return f, nil
}

func parseLine(text []byte) line {
	l := line{text: text}
	content := bytes.TrimSuffix(text, []byte("\n"))
	if len(content) <= len(keyword) || !bytes.HasPrefix(content, []byte(keyword)) {
		return l
	}
	if c := content[len(keyword)]; c != ' ' && c != '\t' {
		return l
	}
	l.nameserver = true

	value := bytes.TrimLeft(content[len(keyword):], " \t")
	if i := bytes.IndexAny(value, " \t"); i >= 0 {
		value = value[:i] // glibc ignores the rest of the line
	}
	l.value = string(value)

	switch addr, err := netip.ParseAddr(l.value); {
	case len(value) == 0:
		l.reason = ReasonNoAddress
	case bytes.IndexByte(value, '\r') >= 0:
		l.reason = ReasonCarriageReturn
	case err != nil:
		l.reason = ReasonNotAnAddress
	default:
		l.addr = addr
	}

	return l
}

// Nameservers returns the addresses of the valid nameserver lines in file
// order, including those after the third that glibc ignores (MAXNS).
func (f *File) Nameservers() []netip.Addr {
	var out []netip.Addr
	for _, l := range f.lines {
		if l.nameserver && l.reason == "" {
			out = append(out, l.addr)
		}
	}

	return out
}

// Malformed returns the nameserver lines resolvers ignore.
func (f *File) Malformed() []Malformed {
	var out []Malformed
	for i, l := range f.lines {
		if l.nameserver && l.reason != "" {
			out = append(out, Malformed{Line: i + 1, Value: l.value, Reason: l.reason})
		}
	}

	return out
}

// WithNameservers returns a copy of f whose nameserver lines are exactly
// addrs: the new lines take the place of the first nameserver line
// (malformed ones included) and every other nameserver line is dropped.
// Without a nameserver line they are appended, after adding a final
// newline if the file lacked one. All other lines keep their bytes. New
// lines always end in "\n": a "\r" would make glibc ignore them.
func (f *File) WithNameservers(addrs []netip.Addr) *File {
	fresh := make([]line, 0, len(addrs))
	for _, a := range addrs {
		fresh = append(fresh, line{text: []byte(keyword + " " + a.String() + "\n"), nameserver: true, addr: a})
	}

	out := &File{lines: make([]line, 0, len(f.lines)+len(fresh))}
	placed := false
	for _, l := range f.lines {
		if !l.nameserver {
			out.lines = append(out.lines, l)

			continue
		}
		if !placed {
			out.lines = append(out.lines, fresh...)
			placed = true
		}
	}
	if !placed {
		if n := len(out.lines); n > 0 && !bytes.HasSuffix(out.lines[n-1].text, []byte("\n")) {
			last := out.lines[n-1]
			last.text = append(bytes.Clone(last.text), '\n')
			out.lines[n-1] = last
		}
		out.lines = append(out.lines, fresh...)
	}

	return out
}

// Render returns the file's bytes.
func (f *File) Render() []byte {
	n := 0
	for _, l := range f.lines {
		n += len(l.text)
	}
	out := make([]byte, 0, n)
	for _, l := range f.lines {
		out = append(out, l.text...)
	}

	return out
}
