# TODO

## Pipeline

- [ ] Restore from local retained dumps (`spec.source: s3 | pvc`) when Backup skipped S3

## Speed and size (Stream mode)

- [ ] Postgres restore without scratch: `pg_restore --jobs` needs a seekable file, so the decrypted dump lands on the volume once. Stream straight into `pg_restore` when `jobs: 1`, and size the volume from the last object size otherwise (needs `status.lastObject` and `backupRef`)
- [ ] MariaDB parallel dump/restore with `mydumper` / `myloader` (per-table files, zstd) behind `jobs > 1`
- [ ] `status.lastObject` follow-ups: add the checksum (with upload verification below) and the compression ratio, and let a Restore default to it (needs `backupRef`)
- [ ] Verify each upload: `rclone check --download` of the object against a sha256 computed in the pipe (`tee >(sha256sum)`), stored in the `.meta` sidecar
- [ ] Bandwidth and IO limits for big dumps (`rclone --bwlimit`, `ionice`, `pg_dump --jobs` capped by DB CPU) so a backup does not starve the primary; prefer a read replica host (`spec.database.readHost`)
- [ ] Continuous archiving for Postgres (WAL via the CNPG Barman/plugin path) for point-in-time recovery; keep logical dumps for portability
- [ ] Incremental PVC archives (`tar --listed-incremental` or restic/kopia) instead of a full tar every run
- [ ] Drop Stage mode and its BusyBox/gpg/rclone images once no CR sets `pipeline.mode: Stage` (before 1.0.0)

## API and controller

- [ ] Restore `spec.schedule` optional. Empty → create a suspended CronJob for `kubectl create job --from=…`
- [ ] Watch Secrets (`secretRef` + restore target secret) instead of 30s requeue on NotFound
- [ ] `spec.backupRef` on Restore: inherit engine, S3 path, and encryption settings from a Backup
- [ ] BackupRun / manual trigger CR or subresource (no `kubectl create job --from=cronjob/…`)

## Security and engines

- [ ] FSGroup per engine, or one shared GID with matching `runAsGroup` (today always Postgres UID 26)
- [ ] Optional TLS for DB connections (`sslmode` / CA Secret for Postgres and MariaDB; Redis TLS)

## Features

- [ ] Restore for `engine: pvc` (extract into a target claim; needs an explicit wipe/overwrite policy and a stopped consumer)
- [ ] Point-in-time PVC archives from a CSI VolumeSnapshot (snapshot → temp claim → tar) instead of the live filesystem
- [ ] `spec.runtime.mode: PersistentPodWithTriggerJob`. Notes: long-lived pipeline Deployment keeps the PVC mounted; PVC-less trigger CronJob writes a run-token ConfigMap and waits on a result ConfigMap (keeps Job status / `kubectl create job --from=`). Scratch must be `$DATA_ROOT/run-$RUN_ID` (HOSTNAME is stable; `already_done_hold` would skip later runs). Stages must loop on the token and must not exit after `.step-job-done` (Deployment restart would skip work). Role limited to those ConfigMaps. Idle memory is all stage requests — prefer VolumeHolder for rare restores.
- [ ] `spec.runtime.mode: PersistentPodWithInPodCron`. Notes: same long-lived pipeline pod as the trigger-Job mode, but a sidecar (e.g. supercronic) fires the run token. No CronJob; manual trigger is annotate/exec; last-run status cannot use Job objects unless a result ConfigMap is added. Implement trigger-Job mode first and share the loop/scratch protocol.
- [ ] Pin the volume-holder Deployment to the bound node without recreating the pod after attach. Notes: adding nodeAffinity after the holder is Running changes the pod template (Recreate → detach). Freeze affinity on first create only, or pin from `volume.kubernetes.io/selected-node` before the holder exists. Do not set `nodeName` on a live template.
- [ ] Dump extras: `spec.database.extraArgs`, `excludeTables`, schema-only / data-only
- [ ] Optional restore-verification Job after backup (ephemeral target; fail Backup on checksum / restore error)

## Tests

- [ ] envtest for CronJob apply

## Done

### Operator skeleton

- [x] Go module and project layout (`cmd`, `api`, `internal`, Helm)
- [x] `Backup` and `Restore` CRDs (`karkive.io/v1alpha1`)
- [x] Engine enum: `postgres` / `mariadb` / `redis`
- [x] Generate deepcopy and CRD/RBAC manifests (`make generate manifests`)
- [x] Owned resource prefix: `karkive-<cr-name>`
- [x] `app.kubernetes.io/component` from `spec.component` (defaults to CR name)
- [x] Operator does not create Secrets; it only reads `spec.secretRef`
- [x] Default image and S3 flags plus `WATCH_NAMESPACE`
- [x] Helm chart to deploy the operator
- [x] Dockerfile, Makefile, samples, unit tests

### Postgres backup

- [x] Pipeline scripts: `cleanup` → `pgdump` → `compress` → `encrypt` → `s3-sync`
- [x] Backup controller: ConfigMap + optional PVC + CronJob
- [x] Split images: busybox, `vladgh/gpg`, CNPG postgres, minio/mc
- [x] PVC or emptyDir via `spec.persistence.enabled`
- [x] Secret keys: `username`, `password`, `s3_access_key`, `s3_secret_key`, `gpg_passphrase`
- [x] Status: `Ready` / `Pending` / `Error` / `Unsupported`
- [x] Backup samples and examples

### Postgres restore

- [x] Pipeline scripts: `cleanup` → `fetch` → `decrypt` → `extract` → `pgrestore`
- [x] Restore controller: ConfigMap + optional PVC + CronJob
- [x] `secretRef` is S3+GPG only; target DB credentials come from `spec.postgresSecret`
- [x] Job defaults: `restartPolicy: Never`, `backoffLimit: 1`
- [x] `useLatestBackupAsFallback` / `dropDatabaseIfExists` / `stripPgAuditExtension`
- [x] Restore samples and examples

### Monitoring

- [x] Operator `/healthz` and `/readyz`
- [x] Helm liveness and readiness probes
- [x] controller-runtime metrics bind address (`:8080`)
- [x] Metrics Service for the operator
- [x] Prometheus `ServiceMonitor`
- [x] Custom metrics per Backup/Restore (last success, duration, failures)
- [x] Alerts for missed schedules and failed Jobs
- [x] Grafana dashboard
- [x] Dashboard redesign: health row of status tiles (size drops and no-finished-job added), last stored object in the table, a backup size row (size over time and share of the 7-day max), and one color set that passes 3:1 on Grafana's light and dark themes (blue Backup, orange Restore, green/amber/red status only)

### MariaDB

- [x] Pipeline scripts: `cleanup` → `mysqldump` → `compress` → `encrypt` → `s3-sync`
- [x] Restore: `cleanup` → `fetch` → `decrypt` → `extract` → `mysqlrestore`
- [x] `spec.mariadbSecret` for target DB credentials

### Redis

- [x] Backup: `redis-cli --rdb`
- [x] Restore: load RDB into an ephemeral `redis-server` and `REPLICAOF` into the target. Non-empty targets require `dropDatabaseIfExists`.
- [x] `spec.redisSecret` for target credentials

### Release and webhooks

- [x] Validating webhooks for Backup/Restore
- [x] CI (tests + image build)
- [x] Publish the operator image to GHCR
- [x] Publish the Helm chart
- [x] Richer status from the last Job (success/failure, failure reason)

### Pipeline

- [x] DRY bash: extract shared `log` / `wait_for` / `hold_until_job_done` / `mark_failed` into one sourced helper (embed `common.sh` for backup and restore)
- [x] MariaDB dump/restore: `--hex-blob` / utf8mb4 / `--databases`; restore strips GTID/DEFINER and recreates with utf8mb4
- [x] Redis restore: ephemeral `redis-server` + `REPLICAOF` (not SCAN+MIGRATE)
- [x] Redis restore without an inbound connection: `spec.redisRestoreMethod: PushToTarget` copies the keys out with `SCAN` + `MIGRATE` from a `redis-server` bound to `127.0.0.1`; `PullInTarget` (`REPLICAOF`) stays the default
- [x] Stream pods with emptyDir scratch get the scratch size added to their ephemeral-storage limit, so the kubelet no longer evicts them at the 1Gi default; Stream restores check free scratch against the object size before downloading
- [x] The Stream scratch check does the byte arithmetic in bash, not awk: the mawk in the redis runner printed free space above 2^31 as `5.23745e+10`, so Redis restores skipped the check
- [x] A Secret that is missing a key (`SecretInvalid`, `TargetSecretInvalid`) is rechecked every 30s like a missing Secret: a CR switched to age before its SealedSecret unsealed stayed in `Error` on its gpg CronJob until something else touched it
- [x] Make S3 sync optional (`spec.s3.enabled`, default true). When false: skip the `s3-sync` container, do not require S3 secret keys or endpoint/bucket. Encrypt still writes `retained/` on the PVC.
- [x] Pick the latest restore object by S3 LastModified (rclone `lsf --format tp`), not by name. Stream object names carry seconds
- [x] Script checks in Go instead of bats: `TestShellcheck` lints each script as the operator composes it (helper + stage body, `sh` for Stage and `bash` for Stream) and maps findings back to the source file and line; CI requires shellcheck. Behaviour tests run the shared helpers under `dash`/`bash` with stub tools (step markers, `.step-failed` on error, log file, `truthy`, zstd level, decompress by suffix, `s3_latest` by modification time, best-effort `s3_prune`)

### Speed and size (Stream mode)

- [x] `spec.pipeline.mode: Stream`: one container per Job, `dump | compress | gpg | rclone rcat` with no plain dump on disk; restore `rclone cat | gpg -d` into the loader
- [x] Postgres custom/directory format with zstd, `pg_restore --jobs`, `vacuumdb --analyze-only`; TimescaleDB loads at the source extension version from a `.meta` sidecar
- [x] rclone instead of mc for Stage and Stream (multipart streaming upload, retries, age-based delete)
- [x] Per-engine runner images, built in CI only when `runner/<engine>/` changes
- [x] Encrypt with `age` (X25519 public key) instead of symmetric gpg: Backups hold only the public key, Restores hold the private key; also faster than gpg on large streams. Covers public-key encryption, so no GPG keypair mode is planned
- [x] `Stream` is the default `spec.pipeline.mode`; `Stage` stays available as an opt-in
- [x] `status.lastObject` on Stream Backups (key, size, duration, Job, completion time): the pod writes it to its termination message and the operator reads it from the successful pod of the last finished Job; a failed Job or a deleted pod keeps the previous object. Exposed as `karkive_backup_last_size_bytes` and `karkive_backup_last_object_timestamp_seconds`, with alert `KArkiveBackupSizeDrop` (below half the largest object of the last 7 days by default)

### API and controller

- [x] Default `dropDatabaseIfExists` to false: replacing a non-empty target (DROP DATABASE, Redis REPLICAOF) must be explicit
- [x] Keep `Ready` = resources admitted/synced. Add `BackupSucceeded` / `RestoreSucceeded` conditions from the last finished Job (do not overload `status.phase`)
- [x] Prefix owned names by kind: `karkive-backup-<name>` and `karkive-restore-<name>` (breaking: migrate or document rename). Alternative: webhook uniqueness across kinds — weaker, still share one CronJob name if both CRs are `app-postgres`
- [x] Event only on create or spec change. Patch status only when phase, conditions, or `lastJob` actually change
- [x] One owned-resource helper parameterized by kind. One `ImageSet` type instead of `BackupImages` + `RestoreImages`
- [x] The webhook rejects `spec.job.restartPolicy: Always`: Jobs only allow `Never` or `OnFailure`, so such a CR used to pass admission and then fail at CronJob apply

### Security and engines

- [x] Stage-mode Postgres restore stopped interpolating unchecked identifiers into SQL: like Stream mode, it fails the Job before any `psql` call unless `PGDATABASE` and the owner role match `[A-Za-z0-9_-]+`, and skips roles from the dump outside `[A-Za-z0-9_.-]+` with a `WARN`; identifiers stay quoted as a second layer
- [x] Stream-mode Postgres restore stopped trusting the TimescaleDB version in the `.meta` sidecar: a `SRC_TS_VERSION` outside `[0-9]+(.[0-9]+)*(-[A-Za-z0-9]+)?` (ASCII) is ignored with a `WARN`, and the restore falls back to the target's default version as when the `.meta` is missing, so whoever can write the bucket can no longer inject SQL through it
- [x] The webhook checks Restore identifiers against the scripts' own rule: Postgres `spec.database.name` and `ownerRole` and MariaDB `spec.database.name` must match `[A-Za-z0-9_-]+`, so a bad name fails at admission instead of in the Job; Redis names and all Backups are not checked
- [x] Stage-mode MariaDB restore fails the Job before any `mariadb` call unless `MYSQL_DATABASE` matches `[A-Za-z0-9_-]+`, like Stream mode

### Features

- [x] `engine: pvc` (Backup only): GNU tar of a read-only source claim (`spec.pvc`), then the shared compress → encrypt → s3-sync stages. `consumerSelector` colocates with RWO consumers.
- [x] Optional `spec.runtime.mode: CronJobWithVolumeHolder`: pause Deployment holds the PVC attached; CronJob pods use required podAffinity on `kubernetes.io/hostname`. Default remains `CronJob`.
