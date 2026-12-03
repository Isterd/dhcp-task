// Package reconciler decides what to do when resolv.conf may have changed.
//
// On every watcher signal it asks the service to observe the file (the
// service records external changes by fingerprint). Then it applies the
// policy: report only logs; enforce reapplies desired after a backoff delay
// that doubles while the file keeps being rewritten. A failed apply of our
// own is retried under any policy. At startup a committed desired state
// that the file does not match is applied once, whatever the policy, to
// finish a write interrupted by a crash. Periodically it also checks that
// writes can be accepted (backup available and caught up) and publishes
// that as write health.
package reconciler
