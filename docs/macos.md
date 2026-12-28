# macOS command-line preview

Targets macOS 11+ arm64/amd64, built on Linux with Go 1.27.2, CGO_ENABLED=0.
**Cross-build is not runtime acceptance.** No GUI/Bluetooth/root daemon or
Apple toolchain is required. Remote grants remain in souls.house.
Current actual-host acceptance is not established; do not call this ready.

## Installation and trust

The Go internal linker adds an arm64 ad-hoc signature. This is **not Developer
ID signing or notarisation**. Verify archive checksums from a trusted channel
with `shasum -a 256`; a checksum is not an authenticity signature. Choose arm64
for Apple Silicon, amd64 for Intel. `arch -x86_64` on Apple Silicon is Rosetta
evidence, not native Intel evidence.

Curl downloads normally have no quarantine flag; browser downloads may.
The owner must deliberately inspect/approve the artifact through their OS.
The installer never removes quarantine, bypasses Gatekeeper, disables SIP/TCC
or grants Full Disk Access. Never paste credentials into chat.

**The usual way:** open the `.dmg` from the release, drag souls.house to
Applications and open it. After one question it installs the companion
(configuration only: not enrolled, not started) and opens at login. No
Terminal, no sudo. On a Mac with an
older release, opening the new app updates the companion and keeps the pairing.
The rest of this section describes the command-line install in the zip.

Unpack, read this file and run `sh install.sh --accept-preview` as the owner,
not sudo. It installs under `~/.local/bin` and `~/Library/LaunchAgents`, refusing
to overwrite an existing installation. For upgrades pause first and retain the
previous binary. `install --user` writes configuration; explicit `resume`
starts an enrolled service. The GUI domain requires a logged-in GUI user.
SSH bootstrap failure is reported, not bypassed via the `user/` domain.
The installed plist can load at the next login.

## Updates

The menu app looks for a new release when it starts, twice a day, and when its
menu is opened (at most once an hour). If it gets no answer, it looks again
after 15 minutes. A newer one shows as
**Update available (vX)**; one click installs it. **Install updates
automatically** does the same without the click. It is off until the owner
turns it on. The download and its checks happen in the background. Right before
the swap an automatic update looks again: it keeps the checked copy and waits
while a resident's operation is running, while a timed desktop session is on,
while the owner is using the menu or a window, and if the owner has turned the
option off. A version that failed is tried again at most twice a day.

The companion inside the app downloads the release zip over HTTPS from GitHub
and checks it against that release's SHA256SUMS. Nothing in it runs or is
installed until macOS confirms that the app is signed with Swombat Limited's
Developer ID (team UH4844U2S3) as `house.souls.menu`, unaltered and notarised,
and that its signed version is the one offered and newer than this one. The two
apps then change places in one step and the new one opens, updating the
installed companion as it would after a download by hand. The old companion
keeps running until no operation is (or for 30 minutes at most), and is then
restarted. An operation that starts in the instant between that last look and
the restart is cut off, as it is by Pause. Pairing, permissions
and the switches stay. If any step before the swap fails, the old app is left
as it was. A build made by hand is never replaced. v0.7.3 and earlier have no
updater, so the first version with one must be installed by hand.

## Pairing and permissions

**The usual way, without Terminal:** in the menu bar app, choose
"Pair this Mac…" (shown while the Mac is not paired yet). No disks are ticked
by default. Leave them all unticked to pair without sharing files, even if
there are no shareable disks. To share files, tick the disks to offer; they
are read-only unless you also allow editing. Press "Get a pairing code".
The app runs `souls-house-companion pair`, shows the
code, and the owner types it on souls.house under Settings → Computers → Add a
computer; the code works for 15 minutes and "Cancel" ends the attempt without
writing anything. When the house approves, the app resumes the companion and
the menu updates. What is offered here is only a ceiling: the owner still
chooses on the website which residents get it. The steps below are the
command-line route.

Pairing does not turn on Chrome or Mac app control. They are separate from
disk sharing and have their own permissions and setup (see [desktop
control](desktop.md)). Running commands starts off and requires a separate
local opt-in and a house grant.

1. `souls-house-companion volumes` shows real OS UUID-based identities.
   APFS Data is distinct from sealed System (denied); a `/` grant cannot
   traverse the `/Users` firmlink. Use Data mount-relative `Users/name/...`.
   Malformed or unexpected APFS volume-group metadata anywhere (including an
   unusual external group) disables the shared-device exception and can deny
   Data too; this is a fail-closed discovery refusal, not a privacy approval.
2. The house owner/admin creates a fresh one-use grant for this Mac and the
   selected residents. Never remint/reuse the Dell's consumed grant. Save an
   independent local ceiling JSON (docs/s1.md, docs/s2.md).
3. Feed enrollment through protected stdin, not argv/history:
   `souls-house-companion enroll --url https://souls.house --request-id ID --policy ceiling.json --token-stdin`.
4. `status --json` and `policy show` reveal no credential. State/credential is
   a 0600 file in an owned 0700 directory, not Keychain. House and local policy
   intersect; neither broadens the other.
5. `pause` durably denies before stopping; `resume` starts/reconnects.
   Status distinguishes owner-disabled Login Items from manager uncertainty.
   macOS 13+ may show “Background Items Added”; the owner may disable it.
  The companion never overrides that choice. It restarts on failure, not on
   a successful pause. Missing/unenrolled/uninstalled state exits successfully
   at login instead of entering a restart loop.

### Pair with a code (no grant file)

`souls-house-companion pair --url https://souls.house --name "NAME" [--volume KEY[=write] ...] [--state-dir DIR]`

With a companion that supports diskless pairing, omit `--volume` entirely
to offer no disks. If supplied, KEY is a grantable `key` from `volumes`
(read unless `=write`). The command
prints `{"event":"code","code":"ABCD-EFGH","expires_at":...}`
and waits. The owner types the code into souls.house Settings, Computers, Add a
computer, and chooses the residents. Then it enrolls and saves state, prints
`{"event":"paired","device_id":...,"paused":true}` and exits 0. A new pairing
is always saved **paused** (also across login) and nothing is shared until
`resume`; the Mac window runs it unless you stopped the pairing.

- The local ceiling is exactly what this device offered, for each approved
  resident, with `execute` false; the house can only grant within it. A resident
  the owner adds later is included too (below). On macOS the **Let residents run commands on this Mac**
  switch writes that flag (see below).
- `{"event":"expired"}` or `{"event":"cancelled"}` exits 3. Any other failure is one
  line on stderr, exit 1. SIGINT/SIGTERM while waiting exits 130 and writes
  nothing; after the house has approved, a signal lets the short enrollment
  finish (it reports `paired` or `uncertain`). Refused up front, with no
  network call, if `state.json` exists or a volume is unknown or denied.
- A lost `/enroll` reply is retried with the same token and request id (the
  house answers from its recovery cache with the same device). If no answer
  ever arrives, or state can't be saved, it prints `{"event":"uncertain"}` and
  exits 4: the house may list this computer; remove it there and pair again.
- The poll secret and enrollment token are never printed or logged.

TCC may deny Documents/Desktop/Downloads, removable/network volumes and iCloud.
A background agent cannot show an interactive prompt. EPERM/EACCES receipts
say `os_permission_denied` with possible TCC/POSIX/ACL causes, separately from
a grant refusal; errno alone cannot prove TCC. Full Disk Access is the owner's
choice. Ad-hoc cdhash changes each build, so permissions granted to one build
do not cover the next: the Settings switch still shows on, but the row is bound
to the old hash. To keep one grant across upgrades, sign every installed build
with `scripts/sign-macos.sh <binary>` before swapping it in. It creates one
self-signed local identity on first use (its own keychain under
`~/Library/Application Support/souls-house/signing/`), so the designated
requirement becomes `identifier "house.souls.companion" and certificate leaf`,
the same for every build. The first grant after switching to it still needs
remove (−) and re-add (+). That key lets a replacement binary keep the grant,
so `~/Library/Application Support/souls-house` is a protected path like the
LaunchAgents directory: residents cannot read, copy or change it through the
filesystem tool. `execute` can, as it can anything the owner can. Verify `accessibility.trusted` after each upgrade
instead of assuming it transferred.

Binary/plist/state/credential and LaunchAgents are protected by opened identity
from filesystem tools, including case/Unicode aliases. This is **not a
sandbox**: execute has full user authority, and broad writes elsewhere can
plant persistent execution. Protected paths do not restrict permitted commands.

## Versioned local execute acceptance

Contract ID: `darwin-process-group-preview-v1-not-proven-for-setsid-double-fork`

Each job has explicit argv/cwd/stdin, scrubbed environment, its own pgid,
1 MiB per-stream output cap (excess drained), and at most 300 seconds.
Empty stdin is EOF. On completion/cancel/pause/stop, TERM then KILL of the
group is attempted before shutdown returns. **setsid/double-fork descendants
can escape and remain running: their cleanup is NOT PROVEN.** This is weaker
than Linux cgroups, not containment.

A best-effort same-UID process-table sweep detects possible remaining group
members, newly started session members and newly reparented processes during
the operation. It may miss escapes or count unrelated apps. It never kills
ambiguous orphans. Receipts include at most 16 `possible_escaped_candidates`
(pid/pgid/ppid/comm/start time), the total count and a truncation flag; other
live companion jobs' pgids are excluded. These and `escape_scan_unavailable`
are detection receipts, never proof of containment. Never copy candidate
process names into audit logs.

Without this exact per-install local opt-in, execute is refused before input
download; read/write remain available.

On macOS, accepting writes `execute: true` into the local ceiling for every
resident already in it, and revoking writes `execute: false`; `policy show`
displays the result. Pairing writes `execute: false` and the menu app has no
per-resident control, so before v0.4.4 the switch could never allow a command.
Installing an update changes nothing: a Mac that accepted under an older build
keeps its stored flags until the switch is turned off and on again. The house's
per-resident grant still narrows it, a resident not in the local ceiling never
gains execute, and a narrower ceiling applied with `policy apply` after turning
it on stays in force until the switch is next turned on. On Linux the lifecycle
never touches the flag.

**Residents added later.** A resident added on the Computers page after pairing
can be given what every resident in the ceiling has: a folder only if all have
it, at the lowest access, and commands only if all have them. The house still
turns each on per resident, and there is nothing to turn on here. (v0.7.3 and
v0.7.4 asked first; a leftover `later-residents.json` is ignored.) To refuse
someone on this Mac whatever the house grants, list them with no folders and
`execute` false. Later residents then get nothing either, unless you list them
with what they may have. `policy apply` refuses a file
that leaves out someone already listed, because they would come back as a later
resident, perhaps with more than they had.

The menu bar app's **Let residents run commands on this Mac** item does this
without Terminal. Turning it on asks once, at the Mac, what the contract
means, then pauses the companion, accepts the contract the companion itself
reports, reads status back and resumes. Turning it off revokes the same way.
Nothing resumes until a readable status says what the permission now is: if
the revoke can't be confirmed, or status can't be read after an accept, the
companion stays paused, the menu says which, and it offers only the actions
that settle it ("Try again to turn commands off", or "Check again" / "Turn
commands off instead"), never a plain Resume. A retry that is itself
inconclusive (status unreadable, or the pause fails) keeps the hold; only a
confirmed revoke or a readable check ends it. That held state survives a
restart of the menu. A pause that was already in place is kept. The house
learns the result only as a display flag
(`execute_lifecycle_accepted` on the ceiling report) so the Computers page can
say when it is off; that flag grants nothing.

The switch can be on while someone on this Mac's own list is still refused: it
was turned on by a version that didn't set each resident, or `policy apply`
refuses them. The menu then shows a dash instead of a tick, says how many, and
offers "Allow commands for everyone here…", which asks the same question as the
switch.

From Terminal:

```
souls-house-companion pause
souls-house-companion execute-lifecycle --accept-contract darwin-process-group-preview-v1-not-proven-for-setsid-double-fork
souls-house-companion resume
```

That Terminal recipe accepts the lifecycle only: every paired resident keeps
the local execute flag it had (pairing writes it off), so it grants nobody
commands. The menu switch passes `--paired-residents` after the owner confirms,
which also sets execute on for every resident paired to this Mac, and with
`--revoke` sets it off again. Add the flag yourself only if that is what you
mean.

A changed contract ID requires fresh acceptance. Local status and every remote
execute receipt identify the weaker lifecycle. House's generic execute boolean
is authority, **not a platform cleanup promise**. This is a reviewed preview
boundary, not the final containment model.
To revoke acceptance: pause, run `execute-lifecycle --revoke`, then resume.
The service also checks unchanged acceptance immediately before delivery.

## Removal and rollback

`uninstall --user` durably denies, stops, revokes in house, erases the credential
only after confirmed revoke, and removes the plist. It retains nonsecret
receipts/ceiling; it never deletes personal files. If revoke fails, retry:
local deny and credential remain so revocation can finish. Remove binary
manually after confirmed uninstall. Re-enrollment requires a **new owner-created
grant**; never destroy the sole working enrollment without authority to restore.
Rollback uses the previous binary only when its state schema is compatible.

## Actual-host gates (not passed by cross-build)

Record OS/architecture, real UUID discovery/restart stability, case/NFC/NFD
protection, root-to-Data firmlink denial, fixture read/write/append/copy/move/
quarantine, denial without bytes, execute stdin/output/timeout/group cleanup
and an explicitly labelled escaping child, in-flight pause/reconnect,
owner-disabled Login Item, disposable-grant revoke/uninstall, next-login
persistence. Gatekeeper/TCC approvals remain the owner's. Blocked/untested
cases stay explicit. Pow's installation follows real-Mac validation.
