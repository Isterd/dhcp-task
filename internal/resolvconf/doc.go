// Package resolvconf parses and renders resolv.conf without losing a byte.
//
// The model is the ordered list of the file's lines, each with its original
// bytes, so Render(Parse(x)) == x for any input. Only nameserver lines are
// interpreted, with the same rules as glibc's resolv/res_init.c:
//   - a line is a directive only when the keyword starts in column 0 and is
//     followed by a space or a tab; comments start with ';' or '#' in
//     column 0;
//   - the address follows spaces and tabs and ends at a space, a tab or the
//     newline. Anything else ('\r', '#', ';') is part of the value, so glibc
//     drops "nameserver 1.1.1.1\r" (a CRLF line) and "nameserver 1.1.1.1#x".
//
// A nameserver line whose value is not an address is kept verbatim, left out
// of Nameservers and reported by Malformed. The package does no I/O.
package resolvconf
