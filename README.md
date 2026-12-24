# thunder-rescue (Go single binary)

Windows-native Thunder fragment rescue tool. No Python, no SSH, no VNT,
no extra runtime dependencies — one static `.exe`.

## Build (any platform, cross-compiles to Windows)

    go build -trimpath -ldflags="-s -w" -o thunder-rescue.exe .

Requires Go >= 1.23 (module uses modernc.org/sqlite, pure Go; it is
compiled in — the exe has no DLL/runtime deps).

## Run on the Windows Thunder machine

1. Copy `thunder-rescue.exe` + `thunder-rescue.json` (from the .example) together.
2. Point `nas_share` at the NAS SMB share serving the qBittorrent save root,
   and `qbit_url` at the NAS qBittorrent WebUI (LAN address).
3. `thunder-rescue.exe status` — read-only sanity check.
4. `thunder-rescue.exe daemon` — sync (2m) / patrol (30m) / organize (60m) loops.
   Or run single shots: `sync --apply`, `organize --apply`, `patrol --apply`
   (all default to dry-run).

## Features

0b kick + replace, fragment organize (SHA-1/MD5-verified splicing),
pending-recheck flush — same semantics as the Python pipeline, minus
VNT tracker/webseed/SSH/pywinauto. Import uses ShellExecute on the
.torrent association + Win32 clicks on Thunder's "新建任务" dialog.

DB-direct task insertion was tested on 2026-12-24: Thunder accepts the
rows but does not auto-start such tasks, so `ui` import is the supported path.

## Patrol semantics

- **Kick**: active Thunder tasks that received 0 bytes ever and are older
  than `patrol_grace_min` are parked (CategoryId=3) and their zero-received
  `.bt.xltd` allocations freed. Kicked infohashes are remembered and never
  re-imported.
- **Replace**: when active downloads drop below `patrol_target_active`,
  candidates are picked from qBittorrent by evidence tier
  (proven swarm > progress+swarm traces > progress > small lottery),
  exported, optionally injected with tracker/webseed URLs, and imported
  into Thunder.
- **Broadcast**: after files land on the NAS share, pending rechecks are
  flushed (debounced) so qBittorrent marks the pieces as have — seeding
  to the swarm begins.

## Requirements

- Windows machine running Thunder (desktop session; UI import needs an
  interactive desktop)
- NAS reachable via SMB share + qBittorrent WebUI (LAN)

## Safety

- Dry-run by default; writes require `--apply` (daemon implies apply).
- Thunder DB is backed up (`.bak-rescue`) before every write; Thunder is
  stopped during DB updates.
- Only SHA-1/MD5-verified data is written during organize; only
  zero-received `.xltd` allocations are ever deleted.
