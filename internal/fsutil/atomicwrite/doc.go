// Package atomicwrite replaces files durably.
//
// Replace writes a temp file in the target's directory, fsyncs it, renames it
// over the target and fsyncs the directory, so a crash leaves either the old
// or the new content, never a torn file. WriteInPlace truncates and rewrites
// the target itself; it exists for bind-mounted files such as a container's
// resolv.conf, where rename fails with EBUSY or EXDEV.
//
// The package knows nothing about what the files contain. It never follows a
// symlink when writing in place, and it never leaves its temp files behind
// on an error path. All file system access goes through the FS interface so
// tests can inject a failure at every step.
package atomicwrite
