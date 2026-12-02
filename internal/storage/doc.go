// Package storage keeps the desired DNS state on disk in two copies: the
// primary on the system disk and the backup on a separate disk, so the
// settings survive the loss of the system disk.
//
// Every write goes to both copies through atomic replacement; a failed
// backup write is undone by a compensating write. On startup the valid copy
// with the highest generation wins and the other is healed. The protocol is
// described in the fs-durability skill. The package does not decide when to
// write; dns.Service does, under its write mutex.
package storage
