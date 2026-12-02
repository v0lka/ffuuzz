# macOS desktop runtime

## Boundary

The desktop distribution targets macOS 14 or later on Apple Silicon. A thin
AppKit/WKWebView host displays the existing embedded SPA. It starts one bundled
`ffuuzz-core desktop` child and owns no campaign, migration or PostgreSQL logic.
The ordinary `serve` and `mcp` commands retain their explicit external database
configuration. Failed external connections never activate managed storage.

```text
FFUUZZDesktop -- private pipes --> CLI composition --> app.Runtime
        |                              |                |
        +-- exact local /ui origin     +-- localdb      +-- drain services
                                               SQL close --> PG stop
```

## Distribution and persistent profile

`Contents/MacOS/pg` contains PostgreSQL executables;
`Contents/Frameworks/postgresql` contains its libraries and modules;
`Contents/Resources/postgresql` contains bootstrap data, licenses and the
versioned `runtime.json` file manifest. The source recipe pins PostgreSQL 16.15
and its published SHA-256. Runtime resources are verified before use; installed
Homebrew paths, first-launch downloads and global PostgreSQL services are not
part of this mode.

The default persistent profile is
`~/Library/Application Support/FFUUZZ/profiles/default`. An explicit native
`--profile-dir` selects another private profile for isolated acceptance.
An ordinary launch without arguments reopens a discovered host from the same
application bundle, including one initially started with an explicit profile;
the default profile is selected when no such host is running. An explicit
profile launch is refused with `APPLICATION_ALREADY_RUNNING` if another host
from that bundle is discovered. The refusal does not activate or stop that host,
prepare the selected profile's WebKit store, or launch a backend. Dismissing its
message quits only the new host; it cannot retry past the refusal. Close the
running application before launching a selected profile. Reopen discovery
selects regular applications. A refused host attempts to become an accessory
before showing its message; a successful change excludes it from those targets
while the message is open.
Failure to change that UI policy still refuses and terminates the new launch.
Application discovery and policy updates remain observational, without an atomic
global host registry. This policy does not route between parallel profiles or
replace the per-profile database lock.
Database files, settings, artifacts and CA stay outside the application bundle.
Replacing the application does not replace or import a user's previous data.
The same explicitly selected `.env` is used for configuration loading and the
settings editor. Effective infrastructure paths and API access are pinned by
desktop composition; the SPA cannot switch the managed database through its
URI editor.

`localdb.Manager` is a concrete infrastructure adapter. CLI registers its
passive instance as `app.Components.DatabaseProcess` before startup side
effects. It owns the profile lock, private bootstrap, credentials, cluster
identity and its PostgreSQL process. SQL runtime ownership remains a separate
database-level guarantee. Bootstrap publishes only a completed, stopped cluster;
unknown existing directories and major-version mismatches are not reset.
Unix sockets are private and short enough for Darwin; PostgreSQL does not
listen on TCP. Orphans require positive identity evidence before any adoption
or signal; ambiguous ownership fails without deleting PID or data files.

## Native control and HTTP

Private bounded JSON lines use schema 1. The host sends `activity` and
`shutdown` commands; EOF also requests shutdown. The child reports stages,
readiness, activity, fixed error codes and the shutdown result. No public HTTP
shutdown route or general JavaScript-to-OS bridge is added.

CLI retains one already-bound `127.0.0.1` listener and configures the exact
address before API construction. Readiness checks its authenticated health
route. The host receives the URL and a random per-run Bearer token over its
own pipe; a main-frame document-start script bootstraps only that exact origin.
Credentials stay out of URLs, web storage and public logs. Existing REST and
stream authentication remains in use. Navigation, child windows and resources
are constrained; exported reports are downloaded rather than executed.

The existing SPA works without an external network in this mode. An exit
warning uses a bounded backend activity projection and in-process model/request
state. Chat and embeddings use the same owned manager collection for this
observation and shutdown; accepted preparation, loading, unloading and active
provider exchanges count as work; loaded idle models do not. This observation
remains advisory: a later shutdown always closes admission
and drains work, even if an earlier observation was idle. Unknown activity is
not treated as idle.

## Shutdown and release gates

The optional manual browser owner contributes to active-work observation. Its
producer/writer join remains before SQL even after a shared observer deadline.
It does not change the WKWebView token bridge. See
[manual capture](../domains/manual-browser-capture.md) for its separate Chrome
acceptance boundary, explicit Stop and durable provenance.

The native close button and Quit share one exit path. Confirmation cancels the
application lifetime. The host reports completion after SQL closure and the
owned PostgreSQL stop, following the [runtime shutdown order](../architecture/layers.md#composition-and-lifetime).
An observer timeout leaves that cleanup in progress. Force-exit is reported as
an abnormal exit with preservation unconfirmed.

A local ad-hoc signed build is distinct from a public release. Distribution
requires Developer ID signing, notarization, clean-machine relocation testing,
actual native import/export/exit acceptance, crash recovery, and backup/restore
using the shipped utilities. Major PostgreSQL upgrades require an explicit
separate migration. Offline managed maintenance must reuse profile locking and
the same manager without starting application producers; copying a live
cluster is not a logical backup.
