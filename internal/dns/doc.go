// Package dns is the domain of dnsmgr: the desired list of DNS servers, its
// version, the sync status against resolv.conf and the use cases that change
// them.
//
// The package knows nothing about gRPC, files or fsnotify. It reaches the
// outside world only through the small interfaces it declares, so storage,
// the resolv.conf applier and the clock can be faked in tests and wrapped
// later (for example by a replicating store in the cluster stage).
package dns
