# 0001: SQLite, one API replica, a separate stateless worker

**Status:** accepted, 2026-11

## Context
The app started on a Postgres server shared with other apps: one more thing
to back up, upgrade and hand out credentials for, for a few hundred rows. The
receipt files already lived on disk, backed up by an encrypted sync. Reading
receipts needs Python's imaging and model SDKs; the rest is a small CRUD API.

## Decision
- **SQLite** (pure-Go `modernc.org/sqlite`, so no cgo on arm64), WAL mode,
  `BEGIN IMMEDIATE`, one file on a local volume. **One API replica** with the
  Recreate strategy, so two processes never open the file.
- **Money as integer cents**, never floats.
- **Two services:** the Go API owns every piece of state (database, files,
  settings, keys, accounting, jobs); the Python worker is stateless and
  receives everything it needs per call. Only the API can reach it.
- **Backups:** a nightly `VACUUM INTO` snapshot written next to the receipts,
  so the existing encrypted sync carries both.

## Consequences
- No database server; restore is one file plus a folder.
- No horizontal scaling, which is fine for a household and the reason for the
  choice.
- In-process state (rate limits, job worker) is safe because there is one
  process.
- The worker can be swapped, scaled, or moved to a GPU machine without touching
  the data.
