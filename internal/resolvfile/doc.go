// Package resolvfile reads and writes the managed resolv.conf.
//
// Read returns what is on disk right now: the bytes, their fingerprint
// (Absent when there is no file) and whether the path is a symlink owned by
// another subsystem. Apply writes new bytes according to the apply mode:
// rename over the file, or truncate and write in place for bind-mounted
// files where rename fails with EBUSY or EXDEV. It never writes through a
// symlink and keeps the file's mode and owner. Parsing lives in
// internal/resolvconf; this package only moves bytes.
package resolvfile
