---
name: resolv-conf
description: Use when parsing, rendering, writing or watching /etc/resolv.conf, and when reasoning about how DHCP clients (dhclient, NetworkManager, dhcpcd, systemd-resolved, resolvconf) rewrite it. Contains verified format rules, how each client writes the file, and the consequences for dnsmgr.
---

# resolv.conf and the programs that rewrite it

Facts below are taken from the sources listed at the end. Anything marked **(unverified)** must be checked against the actual system or source before you rely on it. If you confirm or refute it, record the result in the spec's "Принятые решения" section.

## 1. Format (resolv.conf(5), glibc)

- One directive per line. **The keyword must start the line**, and keyword and value must be on the same line.
- Comments: lines with `;` or `#` **in the first column**.
- `nameserver <addr>`:
  - IPv4 in dot notation or IPv6 in colon notation.
  - Up to **MAXNS = 3** entries are used, one per keyword. They are queried in the listed order; on timeout the next one is tried.
  - With no entries at all, the local machine's name server is used.
- `search <d1> <d2> ...`:
  - Before glibc 2.26: at most 6 domains / 256 characters. Since glibc 2.26: unlimited.
  - If there are several `search` lines, **only the last one is used**.
  - `domain` is the obsolete single-entry name for the same thing.
- `options ...`: `ndots:n` (≤15), `timeout:n` (≤30), `attempts:n` (≤5), `rotate`, `edns0`, `single-request`, `single-request-reopen`, `no-tld-query`, `use-vc`, `no-reload` (2.26+), `trust-ad` (2.31+), `no-aaaa` (2.36+), and others.
- **Reload:** glibc reloads a changed file automatically. `no-reload` (since glibc 2.26) disables this. So a running process sees our change without a restart, except with `no-reload`, an older glibc, or a non-glibc resolver.
- Per-process overrides `LOCALDOMAIN` and `RES_OPTIONS` exist. They are not our concern, but they explain "the file is right but process X behaves differently".

**Not specified by the man page** (decide, implement, document):
- IPv6 **zone IDs** (`fe80::1%eth0`) are not mentioned **(unverified)**. `net/netip` can parse them. Accept them, but log a warning that resolver support depends on the libc.
- Leading whitespace before a keyword, and trailing `# comment` after a value: undefined. Our parser treats a line as a directive only when the keyword is at column 0; any other line is kept **verbatim**.

## 2. Parser/renderer contract (`internal/resolvconf`)

- **Pure**: `Parse([]byte) (*File, error)`, `(*File).Nameservers() []netip.Addr`, `(*File).WithNameservers([]netip.Addr) *File`, `(*File).Render() []byte`. No I/O inside.
- **Lossless.** The model is an ordered list of lines; each line keeps its original bytes. `Render(Parse(x)) == x` byte for byte, including CRLF, missing final newline, blank lines and comments.
- **Replacing nameservers.** Write the new `nameserver` lines at the position of the **first** existing `nameserver` line, and drop the other `nameserver` lines. If there were none, append at the end, adding a final newline if needed. Everything else stays untouched.
- **Comparison** is semantic: `netip.Addr` equality, **order matters** (resolution order).
- **Applied servers:** report all listed nameservers. Flag entries beyond the third as "ignored by glibc (MAXNS=3)". More than 3 in the file means the status is `DRIFTED` with that reason, even if the first 3 match.
- **Malformed `nameserver` value** (not an IP): keep the line verbatim, exclude it from applied servers, and report it in `status_reason`. Never fail the whole parse because of it.

## 3. Who rewrites the file, and how

| Client | When it writes | How it writes | How to stop it touching DNS |
|---|---|---|---|
| ISC **dhclient**, Debian `dhclient-script.linux` (isc-dhcp 4.4.3) | Only if the lease carries search, domain **or** DNS servers | Resolves the symlink (`readlink -f`), builds `<target>.dhclient-new.<pid>`, then **`cat new > target`** (in-place truncate + write; the script's comment says it does this "to handle binds"), then `rm` | `supersede domain-name-servers ...;`, or a `request` list without `domain-name-servers` in `dhclient.conf`; or redefine `make_resolv_conf` in an enter hook |
| ISC **dhclient**, upstream `client/scripts/linux` | Same condition | Builds `/etc/resolv.conf.dhclient-new`, then **`mv -f` over `/etc/resolv.conf`** (rename) | Same |
| ↳ both scripts, lease **without** DNS but with a domain | — | **Keep the old `nameserver` lines** ("keep 'old' nameservers") and rewrite only search/domain | — |
| **NetworkManager**, `rc-manager=symlink` | On connection changes | Writes a regular file. If `/etc/resolv.conf` is a symlink, **leaves it alone** (unless it points to `/run/NetworkManager/resolv.conf`) | `[main] dns=none`; `chattr +i` also forces unmanaged |
| **NetworkManager**, `rc-manager=file` | Same | Writes a regular file. **Follows an existing symlink** and updates its target; never replaces a symlink with a file. In-place vs rename: **(unverified)** | Same |
| NetworkManager, any mode | — | Always also writes its own copy to `/run/NetworkManager/resolv.conf` | — |
| **dhcpcd** | Via its `resolv.conf` hook | Hook script, may delegate to resolvconf/openresolv. Write method **(unverified)** | `nohook resolv.conf` in `dhcpcd.conf`; or `nooption domain_name_servers` |
| **systemd-resolved** (+ networkd) | — | `/etc/resolv.conf` is usually a **symlink** to `/run/systemd/resolve/stub-resolv.conf` (points to the 127.0.0.53 stub) or to `/run/systemd/resolve/resolv.conf` | networkd: `[DHCPv4] UseDNS=no` |
| resolvconf / openresolv | When notified by a DHCP client | Owns the file, often as a symlink into `/run` **(unverified per distro)** | Distro-specific |

## 4. Consequences for dnsmgr (design checklist)

1. **Watch the directory, not the file.** Rename-over replaces the inode, and a watch on the file is lost. fsnotify recommends watching the parent dir and filtering by `Event.Name`.
2. **Handle both write styles.**
   - Rename shows up as Create/Rename on the name.
   - In-place (`cat >`) shows up as Write events on the same inode, with a **window where the file is empty or partial**. Debounce (~200 ms) and parse only after the burst settles.
   - Never treat a momentarily empty file as "DHCP removed all DNS" before the debounce fires.
3. **An external change that keeps our nameservers is still an external change.** Example: dhclient with a no-DNS lease rewrites search but keeps `nameserver` lines. Record `last_external_change_at`; status stays `IN_SYNC` because the nameservers still match `desired`. Tests must cover exactly this.
4. **An external change that drops nameservers** (some clients, or a lease with other DNS) → `DRIFTED`.
   - `report` policy: show it.
   - `enforce` policy: reapply after debounce, with exponential backoff. A DHCP client renewing every N seconds will fight us forever; the backoff and a counter in the log make that visible instead of burning CPU.
5. **Symlinks** mean another subsystem owns DNS (systemd-resolved, resolvconf, NM). Default: do not write, report `RESOLV_CONF_UNMANAGED`. Detect with `os.Lstat`, not `os.Stat`.
6. **Bind mounts.** In containers (Docker, `ip netns exec`) `/etc/resolv.conf` is often a bind-mounted file, and `rename(2)` onto it fails (expected `EBUSY`; verify on the target system, treat `EXDEV` the same). This is why Debian's script switched to `cat >`. Our apply step needs a fallback, configured as `apply_mode: auto|rename|inplace`, default `auto`: try rename; on `EBUSY`/`EXDEV` (or `EROFS` when the temp file cannot be created next to it) fall back to in-place write and log once at `Warn`. See `fs-durability`.
7. **Our own writes must not be reported as external.** Remember the sha256 of the bytes we last wrote. A watch event whose file content hashes to that value is ours. Compare content, not mtime: mtime has coarse resolution and is set by both writers.
8. **Preserve mode and owner** of the existing file (normally `0644 root:root`). Resolvers in unprivileged processes must still be able to read it.
9. **Telling the operator about DHCP.** When drift is detected repeatedly, the log message names the likely culprits and how to make them leave DNS alone (table above). Do **not** edit DHCP client configs ourselves: that is outside the service's responsibility and the customer's DHCP setup is not ours to control.

## Sources

- resolv.conf(5): https://man7.org/linux/man-pages/man5/resolv.conf.5.html
- dhclient-script(8), dhclient.conf(5) (Debian bookworm): https://manpages.debian.org/bookworm/isc-dhcp-client/dhclient-script.8.en.html, https://manpages.debian.org/bookworm/isc-dhcp-client/dhclient.conf.5.en.html
- Debian `dhclient-script.linux` (isc-dhcp 4.4.3-P1-8): https://sources.debian.org/src/isc-dhcp/4.4.3-P1-8/debian/dhclient-script.linux
- Upstream ISC linux script (NetBSD mirror): https://nxr.netbsd.org/xref/src/external/mpl/dhcp/dist/client/scripts/linux
- NetworkManager.conf(5): https://networkmanager.dev/docs/api/latest/NetworkManager.conf.html
- dhcpcd.conf(5): https://man.archlinux.org/man/dhcpcd.conf.5
- fsnotify README: https://github.com/fsnotify/fsnotify
