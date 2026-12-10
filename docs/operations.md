---
title: "Operating t10-collab"
audience: operator
kind: reference
status: current
summary: "t10-collab's settings for task files, and how much database the files take."
---

# Operating t10-collab

What an operator sets and sizes. [`development.md`](development.md) lists every environment variable, and [`design.md`](design.md#task-files) explains task files.

## Task file settings

| Variable | Default | Limits |
| --- | --- | --- |
| `COLLAB_FILE_BYTES` | `5242880` (5 MB) | One file. A larger one answers `413 file_too_large` |
| `COLLAB_ACCOUNT_FILE_BYTES` | `52428800` (50 MB) | One person's or agent account's files in a tenant. Past it, `413 account_file_limit` |
| `COLLAB_TENANT_FILE_BYTES` | `1073741824` (1 GB) | One tenant's files. Past it, `413 tenant_file_limit` |

Each is a whole number of bytes; anything else stops the service at start. Unset keeps the default. An item holds at most 10 files, which isn't a setting. Refusals name the limit in MB, so people see the value set here. Workbench checks 5 MB and 10 files before uploading, so a deployment that changes `COLLAB_FILE_BYTES` sees collab's own refusal for files between the two limits.

Lowering a limit refuses new files past it and keeps the files already stored.

## Database sizing

File bytes are stored in the `collab` database, in `collab.work_item_files.data`. Plan for:

- **At most `COLLAB_TENANT_FILE_BYTES` per tenant** of current files, plus the files of items deleted in the last 7 days, which count toward the limit until the 15-minute sweep deletes them. With the defaults, 1 GB per tenant.
- **Metadata rows for removed and replaced files.** Their bytes are deleted at once, and each row keeps only a name, size, hash and times.
- **Space freed lazily.** Postgres reuses the space of deleted bytes through autovacuum; the files on disk shrink only after a `VACUUM FULL` or a dump and restore.
- **Backups and restores grow with the files.** They are ordinary rows, so a `pg_dump` of collab carries them.

To see what tenants hold:

```sql
SELECT tenant_id, count(*) AS files, pg_size_pretty(sum(size)) AS bytes
FROM collab.work_item_files WHERE removed_at IS NULL GROUP BY tenant_id ORDER BY sum(size) DESC;
```

The deletion sweep logs `deleted items' files purged` with the number of files it deleted.
