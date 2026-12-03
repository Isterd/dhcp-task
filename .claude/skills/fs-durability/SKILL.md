---
name: fs-durability
description: Use when writing any code that persists data to disk in this repository — the state store (primary + backup copies), atomic file replacement, applying changes to resolv.conf, and recovery on startup. Defines the write protocol, the on-disk state format, two-copy commit semantics and how to test crash and corruption cases.
---

# Durable file writes (dnsmgr)

The service promises that settings survive loss of the system disk. That promise is only as good as the write path. Follow this protocol exactly. Deviations need a spec entry with a reason.

## 1. Atomic replace (`internal/fsutil/atomicwrite`)

Use this for our own files: state copies, and resolv.conf when rename is possible.

1. Create the temp file in the **same directory** as the target, so it is on the same filesystem and `rename` stays atomic:
   ```go
   os.CreateTemp(dir, "."+base+".*.tmp")
   ```
2. Write all bytes. Check the `n` and the error.
3. Set mode and owner on the temp file **before** rename:
   - mode: from the existing target, or the configured default;
   - owner: `Chown` only when the target exists and we run as root; otherwise skip and do not fail.
4. `f.Sync()`, then `f.Close()`. Both errors matter.
5. `os.Rename(tmp, target)`.
6. **fsync the parent directory**: open the dir, `Sync()`, `Close()`. Without it, the rename may not survive a power loss even though the data did.
7. On **any** error after step 1: remove the temp file, best-effort, and return the original error wrapped. No `*.tmp` litter.

Never do these to our own state files:
- truncate in place;
- `os.WriteFile` over the target.

## 2. In-place fallback (resolv.conf only)

When rename onto the target fails with `EBUSY` or `EXDEV` (typical for a bind-mounted `/etc/resolv.conf` in containers), or the temp file cannot be created because the directory is read-only (`EROFS`, e.g. `docker --read-only` with a writable bind-mounted file), and the config says `apply_mode: auto|inplace`:
- Open the target `O_WRONLY|O_TRUNC`, write the whole content with **one** `Write` call, `Sync()`, `Close()`.
- Accept and document the cost: readers can observe an empty or partial file for a moment. This is the same trade-off Debian's dhclient-script makes.
- Log once at `Warn` that the fallback is active, with the errno.

Never use this for state copies.

## 3. State document format

```json
{
  "schema_version": 1,
  "generation": 42,
  "updated_at": "2026-12-02T17:00:00Z",
  "node_id": "ctrl-a",
  "servers": ["10.0.0.53", "2001:db8::53"],
  "checksum": "sha256:<hex>"
}
```

- `checksum` is the sha256 over the **canonical** serialization of the document **with `checksum` set to empty**: fixed field order, no insignificant whitespace, UTF-8. Writing and verifying must call the same function.
- `generation` is `uint64`, strictly increasing; every successful write is `+1`. Never reuse or decrease it, even in a compensating write (§5).
- `schema_version`: refuse to load a document from a **newer** schema; that would be a downgrade. Migrate older schemas explicitly.
- Unknown fields are an error in our own documents (`DisallowUnknownFields`). A silently ignored field is a silently lost setting.
- Size limit when reading (e.g. 1 MiB). Anything bigger is corruption, not data.

## 4. Two copies: primary and backup

- Primary: `<state_dir>/state.json` (system disk). Backup: `<backup_dir>/dnsmgr/state.json` (backup disk).
- **Backup availability check:**
  - `backup_dir` exists and is a directory. **Do not create `backup_dir` itself**: a missing mount point means "unavailable", not "create an empty dir on the system disk and pretend".
  - Only our subdirectory inside it is created (`0750`).
  - Writable: a probe via `CreateTemp` + remove.
  - With `require_mountpoint: true`: `st_dev` of `backup_dir` differs from `st_dev` of its parent.
- **Loading at startup:**
  1. Read both copies; verify size, JSON, schema, checksum.
  2. Pick the **valid copy with the highest generation**. Equal generation with different content is impossible by construction. If seen, treat it as corruption of both, log at `Error`, and keep the primary.
  3. Heal: rewrite the missing, stale or invalid copy from the chosen one.
  4. Never delete an invalid copy. Rename it to `state.json.corrupt-<unix-ts>` for inspection, then write the healed one.
  5. No valid copy at all → empty state (or bootstrap from resolv.conf if configured), generation 0, and a loud `Warn`.

## 5. Write semantics (commit protocol)

For every mutating request, holding the service write lock:

1. **Precheck the backup** (§4). If unavailable and `backup.required: true` → reject with `BACKUP_UNAVAILABLE` **before** touching anything.
2. Build the new document with `generation = current + 1`.
3. Write the **primary** (§1).
   - Failure → nothing changed. Return the error; the in-memory state is unchanged.
4. Write the **backup** (§1).
   - Failure → the primary is ahead of the backup and the client must not be told "OK". Do a **compensating write**: rewrite the primary with the **previous servers** and `generation = current + 2`, so that both copies converge on the old content, and the higher generation means a restart cannot resurrect the rejected change. Return `BACKUP_UNAVAILABLE`.
   - If the compensating write fails too → health of the write service becomes `NOT_SERVING`, return `STATE_CORRUPTED` (Internal), and log both errors. The startup procedure (§4) resolves it on restart.
5. Update the in-memory state to the new document.
6. Apply to resolv.conf (see `resolv-conf` §4 and §2 here). An apply failure does **not** roll back the state: desired is committed, the status shows `DRIFTED`, the reconciler retries, and the client gets `APPLY_FAILED` with the committed generation in the details.

A crash between any two steps is resolved by §4 on restart: the highest valid generation wins, and the client saw no response (outcome unknown, the standard contract).

## 6. Permissions

- State dir `0750`, state files `0640`.
- resolv.conf: preserve the existing mode and owner; default `0644` when creating.
- Never `chmod` or `chown` anything outside our own files and resolv.conf.

## 7. Testing durability

- Use `t.TempDir()` for both "disks". To simulate a missing backup mount, point `backup_dir` at a non-existent path.
- Fault injection goes through the small FS interface `atomicwrite`/`storage` declare: fail on the N-th call of `Write`, `Sync`, `Rename` or `SyncDir`. Cover each step of §1 and §5.
- Corruption cases:
  - truncated JSON;
  - valid JSON with a bad checksum;
  - newer `schema_version`;
  - unknown field;
  - oversized file;
  - equal generation with different content.
- Crash simulation: write the files as they would look after a crash at each step boundary (old primary + new backup, new primary + old backup, leftover `*.tmp`), then start the store. Assert which generation wins and that the store heals.
- Assert that no `*.tmp` files remain after every failure path.
- Permission-based tests skip under root (see `go-testing` §4).

## Checklist

- [ ] Temp file in the same dir; `Sync` before `Close`; `Close` checked; dir fsync after rename; temp removed on error.
- [ ] In-place write only for resolv.conf, only on `EBUSY`/`EXDEV`/`EROFS`, only if the config allows it, logged.
- [ ] Checksum over the canonical form; generation strictly increasing, including compensating writes.
- [ ] Backup precheck before writing; `backup_dir` itself never created.
- [ ] Load picks the highest valid generation, heals the other copy, keeps corrupt files aside.
- [ ] Every failure path in §5 has a test, and no `*.tmp` is left behind.
