// Package watcher tells the reconciler that resolv.conf may have changed.
//
// It watches the file's directory, not the file: DHCP clients that rename a
// new file over resolv.conf replace the inode, and a watch on the file
// itself would be lost (resolv-conf skill §4). Events for the file's name
// restart a debounce timer; when the burst settles, one signal goes into a
// channel of capacity 1. A periodic rescan and every fsnotify error
// (including queue overflow) send the same signal, so a missed event costs
// at most one rescan interval. The watcher never reads the file: deciding
// whether anything changed is the reconciler's job.
package watcher
