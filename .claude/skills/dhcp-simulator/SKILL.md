---
name: dhcp-simulator
description: Use when you need to reproduce an external modification of resolv.conf — in watcher/reconciler tests, manually against a local `bin/dnsmgrd --config configs/local.yaml`, or when documenting failure scenarios. Lists which real DHCP client behaviour each mode models, the expected service reaction, and the Go test helper (watchertest) that implements the modes.
---

# DHCP simulator

The service cannot control the customer's DHCP client, so we model it: each mode below rewrites a resolv.conf the way a real client does. The reasoning behind each mode is in the `resolv-conf` skill, §3.

## Safety

- Manual reproductions only touch `.local/etc/resolv.conf`, the path `configs/local.yaml` configures. Tests only touch `t.TempDir()`.
- Never run these commands against `/etc`, `/run`, `/var` or any other system path.

## Modes → expected reaction

| Mode | Models | File effect | Expected reaction (`drift_policy: report`) | Extra with `enforce` |
|---|---|---|---|---|
| `rename` | upstream ISC dhclient-script (`mv -f`) | new inode; Create/Rename event on the name | `last_external_change_at` set; `DRIFTED` if nameservers ≠ desired | reapplied after debounce |
| `inplace` | Debian dhclient-script (`cat new > target`) | same inode; truncate + Write events | same as `rename`; **no** false "empty" state during the write | same |
| `inplace`, partial | a slow writer | the file is half-written for a moment | debounce hides the partial state; exactly **one** external change is recorded after the write settles | same |
| `delete-create` | naive scripts | Remove, then Create | while the file is missing: status `UNKNOWN` with a reason, GET does not fail; after Create: as `rename` | if still missing after the debounce, recreated with desired |
| `no-dns` | lease with a domain but no DNS: search rewritten, old nameservers kept | content changes, nameservers unchanged | external change recorded, status stays **`IN_SYNC`** | nothing to do |
| `wipe-dns` | a client that writes without nameservers | no `nameserver` lines | `DRIFTED`, applied = empty | reapplied |
| `symlink <target>` | systemd-resolved / resolvconf taking over | the path becomes a symlink | status reports `RESOLV_CONF_UNMANAGED`; writes are rejected with that reason | **not** reapplied: we do not fight another owner |
| `flap N S` | DHCP renewals every S seconds | N rename writes | N external changes recorded | reapply with exponential backoff; the log shows the counter and names the likely culprit |

These rows are acceptance criteria. Every row must have:
- a Go test (watcher/reconciler);
- a manual recipe in `docs/failure-scenarios.md`, written with plain shell commands over `.local/etc/resolv.conf`.

Plain-command equivalents for those recipes (`f=.local/etc/resolv.conf`, new content prepared in `new`):

| Mode | Commands |
|---|---|
| `rename` | `cp new "$f.tmp" && mv -f "$f.tmp" "$f"` |
| `inplace` | `cat new > "$f"` |
| `inplace`, partial | `head -c 20 new > "$f"`, pause, `tail -c +21 new >> "$f"` |
| `delete-create` | `rm "$f"`, pause, `cat new > "$f"` |
| `no-dns` | `{ echo 'search corp.example'; grep '^nameserver' "$f"; } > "$f.tmp" && mv -f "$f.tmp" "$f"` |
| `wipe-dns` | `grep -v '^nameserver' "$f" > "$f.tmp" && mv -f "$f.tmp" "$f"` |
| `symlink` | `cp new .local/run/other-resolv.conf && ln -sfn "$PWD/.local/run/other-resolv.conf" "$f"` |
| `flap N S` | the `rename` command N times, S seconds apart |

## Go test helper

Tests implement the modes in Go in a test-only helper package, e.g. `internal/watcher/watchertest`:

```go
// Package watchertest reproduces how DHCP clients rewrite resolv.conf.
// Keep in sync with the dhcp-simulator skill.
func Rename(t *testing.T, path string, content []byte)
func InPlace(t *testing.T, path string, content []byte)
func InPlacePartial(t *testing.T, path string, content []byte, split int, pause <-chan struct{})
func DeleteCreate(t *testing.T, path string, content []byte)
func Symlink(t *testing.T, path, target string, content []byte)
```

- `InPlacePartial` takes a channel instead of a sleep, so a test controls exactly when the second half is written. This is deterministic and needs no timing.
- The helper builds content with `internal/resolvconf` render functions. `NoDNS` and `WipeDNS` are content transformations, not separate write styles: combine them with any writer.
- When a mode is added or changed, update the helper and the tables above **in one commit**.
