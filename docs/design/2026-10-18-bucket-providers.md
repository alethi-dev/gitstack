# Bucket provider for GitStack's cloud storage

Research for open question 1 of `docs/design/2026-10-17-cloud-storage.md` and the step-6 provider checklist. Every page cited was read on 2026-10-18 unless noted. Nothing in the repo or any account was changed. Unverified claims are marked U.

## Answer

1. **Recommend: Tigris, on its own account, one bucket per environment, Single-region `sjc` (San Jose).** It is the only candidate whose docs cover every step-6 need:
   - create-only PUT;
   - soft delete for 7 to 90 days;
   - prefix lifecycle rules;
   - per-key IAM that can write without delete.

   It also has free egress and sits in the same metro as our Railway service.
2. **Runner-up: Cloudflare R2.**
   - For: it has the most explicit create-only and consistency guarantees of any provider, free egress, and the lowest cost at 100x.
   - Against: there is no versioning or soft delete, and no long-lived key can write without being able to delete.
3. **Railway's own buckets run on Tigris but are not ready.** Railway documents no versioning, no lifecycle rules and no object lock, and gives one read-write key per bucket.
4. **AWS S3 is the fallback that documents everything**, including payload-hash checks and `Expect: 100-continue`. It costs about $1,800/month at 100x, almost all of it egress.
5. **Ruled out:**
   - **B2** returns 501 for `If-None-Match: *`.
   - **DigitalOcean Spaces** documents no conditional PUT, has no key without delete rights, and has broken ListObjectsV2 pagination.
   - **Wasabi** caps free egress at the amount stored, and we read about 20 times that.
   - **GCS** has no `If-None-Match: *` on PUT and no SHA-256 checksums.
   - **MinIO**'s upstream repo is archived.

Only AWS documents that it checks the signed payload hash. Run the contract suite (see Testing) before trusting any provider. **Tigris passed it on 2026-10-19:** it refuses an overwrite and a body that does not match the signed payload hash. It ignores the `x-amz-checksum-sha256` header, which the client sends but does not rely on.

**Risk if we pick Tigris:**
- it publishes no durability figure;
- it had a one-hour San Jose outage on 2026-08-02;
- Antithesis found cache-coherence bugs in testing.

Put the design's planned nightly second-bucket copy on R2, so a Tigris loss never takes the only copy. If Tigris fails the contract suite, swap the roles: R2 becomes primary, with a credential minter for the write-without-delete keys.

## What our client relies on

From `internal/storage/objstore/s3.go` and `open.go`:

- **SigV4**, header-signed, with a real hex `x-amz-content-sha256` (never `UNSIGNED-PAYLOAD`).
- **PutObject:**
  - sends `If-None-Match: *`, `X-Amz-Checksum-Sha256` and `Expect: 100-continue`;
  - checks every 412 against what the key holds: the same bytes are success (an attempt stored before its answer was lost, or the request sent on again by the bucket's front end), other bytes are `ErrExists`, and a check that fails is retried;
  - treats these errors as `ErrChecksum`: `BadDigest`, `XAmzContentSHA256Mismatch`, `XAmzContentChecksumMismatch`, `InvalidDigest`, `IncompleteBody`;
  - retries on 5xx, 408 and `ConditionalRequestConflict`.
- **HeadObject** with `X-Amz-Checksum-Mode: ENABLED`, after a 412. A reported SHA-256 that matches settles it; with none, or one in another form, the client downloads the object and hashes it.
- **GetObject**, plain and with `Range`.
- **ListObjectsV2** with continuation tokens.
- **DeleteObject.**
- **CreateBucket**, in tests only.
- **Path style** is the default when an endpoint is set. Virtual-hosted needs `?path_style=false`.
- **No multipart upload.** The provider's single-PUT limit is therefore our pack size limit: about 5 GiB on R2, AWS, Wasabi and DigitalOcean; U on Tigris.

## Where our servers run

- **Our service:** `railway status --json` shows the `gitstack` service in `sfo` ("US West, California"). The project has no buckets yet, and the volume holds 1,332 MB of 5,000 MB.
- **Railway buckets:** they live in `sjc` and "run on Tigris's metal servers" (https://docs.railway.com/storage-buckets).
- **Public internet only:** "Buckets are currently only accessible via public networking." Every option, Railway's own included, is reached over the public internet.
- **Upload cost:** uploads leave our service as Railway egress at $0.05/GB, whatever the provider (https://docs.railway.com/storage-buckets/billing). That's $5 per 100 GB uploaded.

## Comparison

P = documented pass, F = fail, U = unverified, P* = partial. "tested" = what our contract suite found (`mage storage s3test`).

| Provider | INM:* gives 412 | Payload hash checked | checksum-sha256 checked | Strong RAW + LIST | URL style | 100-continue | Versioning / soft delete | Prefix lifecycle | Write-no-delete key | Object lock | Egress | Small $/mo | 100x $/mo |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| Tigris (single-region sjc) | P, tested | P, tested | F, tested (ignored) | P | virtual-hosted only (new buckets) | P, tested | P (soft delete 7-90 d) | P (10 rules) | P (IAM) | F | free | 0.50 | 69.80 |
| Cloudflare R2 | P (atomic) | U | U | P | both | U | F | P | P* (temp creds only) | P* (prefix bucket locks) | free | 0.00 | 47.25 |
| Railway bucket | U | U | U | U | virtual-hosted | U | F | F | F (one R/W key) | F | free | 0.15 | 15.00 (needs Pro) |
| AWS S3 us-west-1 | P | P | P | P | both | P | P | P | P | P | $0.09/GB | 9.76 | 1,818.20 |
| GCS (XML) | F | U | F | P | both | U | P | P | P | P | $0.12/GiB | 12.51 | 2,356.26 |
| Backblaze B2 | F | U | U | U | both | U | P | P | P* | P | free to 3x storage | 1.70 | 176.88 |
| Wasabi | U | P | U | P | both | U | P | P | P* | P | free only while egress <= storage | 7.99 | 7.99, but breaks fair use |
| DO Spaces | F | U | P* | U | virtual-hosted | U | P | P* | F | U | 1 TiB included | 5.00 | 209.76 |

Small = 10 GB stored, 50k PUTs, 500k GETs and 200 GB egress a month. 100x = 1 TB, 5M PUTs, 50M GETs and 20 TB egress.

## Per-provider notes

### Tigris

- **Conditional PUT:**
  - documented: "Use `If-None-Match: "*"` to write only if the object does not already exist. Returns `412 Precondition Failed`" (https://www.tigrisdata.com/docs/objects/conditionals/);
  - Single-region and Multi-region buckets evaluate against the latest write, while Global and Dual-region buckets can see stale state across regions (https://www.tigrisdata.com/docs/buckets/locations/). **Use Single-region.**
- **Consistency:** Single-region is strong, including list-after-write (https://www.tigrisdata.com/docs/concepts/consistency/).
- **Payload hash and checksum mismatch** (contract suite, 2026-10-19):
  - a body that does not match the signed payload hash is refused with `XAmzContentSHA256Mismatch`, and nothing is stored. This is the check the storage core relies on;
  - a body that does not match `x-amz-checksum-sha256` is stored anyway: Tigris ignores the header. The client's own streaming check and the payload hash still stop damaged bytes. After a 412, the client downloads the stored file and hashes it, since the HEAD reports no checksum to compare.
- **Write-once:** `PutIsWriteOnce` passed in 0.9 s, so a refused put is refused before the body is sent.
- **Addressing:**
  - no path style on new buckets (https://www.tigrisdata.com/blog/virtual-hosted-urls/);
  - endpoint `https://t3.storage.dev`, region `auto`.
- **Deletion safety:**
  - soft delete with 7-90 day retention, billed like live data (https://www.tigrisdata.com/docs/buckets/soft-delete/). A purge with `X-Tigris-Soft-Delete: true` bypasses retention. Whether a key without `s3:DeleteObjectVersion` is blocked from that purge is U.
  - Up to 10 prefix lifecycle rules (https://www.tigrisdata.com/docs/buckets/objects-expiration/).
  - No object lock and no versioning.
- **Scoped keys:** IAM policies with Allow/Deny, with `s3:PutObject` separate from `s3:DeleteObject` (https://www.tigrisdata.com/docs/iam/policies/supported-actions/). Create keys with `no_default_allow`; the bucket "ReadWrite" role includes delete.
- **Price** (https://www.tigrisdata.com/pricing/):
  - $0.02/GB-month;
  - Class A $0.005/1k, Class B $0.0005/1k;
  - DELETE is free, egress is free, and failed requests (412 included) are not charged;
  - free tier: 5 GB, 10k Class A, 100k Class B.
- **Operations:**
  - no published durability number;
  - status page: San Jose 99.88% over Jul-Oct 2026, with a one-hour outage on 2026-08-02;
  - Antithesis found cache-coherence bugs (https://antithesis.com/blog/2026/tigris_report/);
  - the Terraform provider has no access-key or IAM resources.

### Cloudflare R2

- **Conditional PUT:** create-only is atomic. "It is therefore safe to rely on `If-None-Match: *`" (https://developers.cloudflare.com/r2/reference/consistency/). Same-key writes are limited to 1/s.
- **Consistency:** strong read-after-write and strong LIST, globally.
- **Payload hash and checksum mismatch:** U.
  - Release notes say sha256 checksums are supported.
  - HeadObject documents no checksum mode, so expect our download-and-hash fallback.
- **Addressing:** both styles work, and `us-east-1` aliases to `auto`.
- **Deletion safety:**
  - no versioning;
  - prefix lifecycle, applied within 24 h of expiry;
  - prefix bucket locks that block deletes and overwrites for a set period (https://developers.cloudflare.com/r2/buckets/bucket-locks/). A 7-day lock on `repos/` would block deletes of packs under 7 days old, which fits compaction's one-week wait.
- **Scoped keys, P\*:**
  - long-lived tokens' narrowest write level, "Object Read & Write", includes delete (https://developers.cloudflare.com/r2/api/tokens/);
  - temporary credentials can drop DeleteObject, but only with local signing using the parent secret (https://developers.cloudflare.com/r2/api/s3/temporary-credentials/);
  - that means a minter service, plus support in our client for rotating session tokens.
- **Price:**
  - $0.015/GB-month;
  - Class A $4.50/M, Class B $0.36/M;
  - egress free;
  - free tier: 10 GB, 1M Class A, 10M Class B.
- **Operations:**
  - eleven 9s durability;
  - full-failure incidents on 2025-02-06 (59 min) and 2025-03-21 (writes failing for 67 min), with no data loss reported.

### Railway buckets

- **Not yet supported:** "Object versioning, Object locks, Bucket lifecycle configuration" (https://docs.railway.com/storage-buckets). Conditional writes and checksums aren't mentioned (U).
- **Credentials:** one read-write credential per bucket, with "no read-only variant". Each environment gets an isolated bucket.
- **Recovery:** no backups or snapshots. A deleted bucket can be restored for 52 hours.
- **Price:**
  - $0.015/GB-month, with all operations and egress free;
  - Hobby is capped at 1 TB total, and uploads beyond it fail;
  - the hard usage limit suspends access.
- **Verdict:** attractive except that it fails deletion-safety layers 6 and 7 as documented today.

### AWS S3

Everything is documented:
- **Conditional PUT:** a 412, or a retryable 409 on a concurrent race. It can be enforced by bucket policy.
- **Payload hash and checksum:** both checked, and a mismatch is rejected.
- **Consistency:** strong.
- **Expect:** `100-continue` is honored.
- **Deletion safety:** versioning, prefix lifecycle, Object Lock, and IAM without `s3:DeleteObject`.
- **Price:**
  - us-west-1 storage $0.026/GB, PUT $0.0055/1k, GET $0.0044/10k;
  - egress $0.09/GB after the first 100 GB;
  - egress is waived for customers leaving AWS.

### Ruled out

- **GCS:** create-only needs `x-goog-if-generation-match: 0`, and it has only MD5/CRC32C checksums. Egress is $0.12/GiB.
- **Backblaze B2:** `If-None-Match: *` returns 501, according to repeated secondary reports, for example https://forum.proxmox.com/threads/pbs-s3-backblaze-api-error-notimplemented.169167/
- **Wasabi:** egress is free only while it's at or below the amount stored, there's a 1 TB minimum charge, and a 90-day minimum storage duration. Packs that compaction replaces after a week would still be billed for 90 days.
- **DigitalOcean Spaces:** no conditional PUT, "does not currently support list-objects-v2 pagination", and per-bucket keys are "Read or Read/Write/Delete".
- **MinIO:** archived upstream (2026-04-25). On Railway it would sit on one volume, which is the single disk this design removes. Keep it for local tests only.
- **Also looked at briefly:** Hetzner (EU only), Akamai/Linode, Vultr, Supabase and Storj. None documents `If-None-Match: *` on PutObject.

## Worked costs

Free tiers are applied. LIST, HEAD and DELETE requests aren't counted. Railway's $0.05/GB egress on uploads applies to every provider equally and is left out.

| Provider | Small (10 GB, 50k PUT, 500k GET, 200 GB out) | 100x (1 TB, 5M PUT, 50M GET, 20 TB out) |
|---|---|---|
| Railway bucket | $0.15 | $15.00 (at the Hobby 1 TB cap; needs Pro) |
| Cloudflare R2 | $0.00 | 14.85 + 18.00 + 14.40 + 0 = $47.25 |
| Tigris | $0.50 | 19.90 + 24.95 + 24.95 + 0 = $69.80 |
| AWS S3 us-west-1 | $9.76 | 26.00 + 27.50 + 22.00 + 1,742.70 = $1,818.20 |
| GCS us-west1 | $12.51 | $2,356.26 |
| Backblaze B2 | $1.70 | $176.88 |
| Wasabi | $7.99 (breaks fair use) | $7.99 (breaks fair use) |
| DO Spaces | $5.00 | $209.76 |

**Leaving:** egress for a full 1 TB move off is $0 on Railway, R2, Tigris, B2, Wasabi and DigitalOcean. On AWS and GCS it's about $90 to $120 at list price, and both waive it for customers who leave. Lock-in is low: our client speaks plain S3, so moving is a copy plus one `GITSTACK_OBJSTORE` change. Only the deletion-safety settings need redoing.

## Deal-breakers and design notes

1. **B2:** 501 on `If-None-Match: *`.
2. **GCS:** no `If-None-Match: *` and no SHA-256.
3. **DigitalOcean Spaces:** no conditional PUT, broken pagination, and no write-without-delete key.
4. **Wasabi:** the egress ratio, plus the 90-day minimum.
5. **Railway buckets:** fail layers 6 and 7 as documented today.
6. **R2:** layer 7 needs a credential minter, plus support for rotating session tokens in our client.
7. **Tigris and Railway:** reject path style on new buckets. Prod config needs `?path_style=false`.
8. **No multipart:** packs are capped at the single-PUT limit. Fine today; multipart is needed before multi-GB base packs.

## Testing before trusting a provider

**What the suite assumes.** `internal/storage/objstore/s3_test.go` reads `GITSTACK_TEST_S3_ENDPOINT`, `GITSTACK_TEST_S3_ACCESS_KEY` and `GITSTACK_TEST_S3_SECRET_KEY`; `CI=1` makes an unreachable endpoint fail instead of skip. It hard-codes:
- the bucket `gitstack-test`;
- the region `us-east-1`;
- `PathStyle: true`;
- a CreateBucket call.

**R2 runs as-is**, with a throwaway bucket and a temporary Admin Read & Write token. Run it in a normal terminal, because Go TLS can fail inside the Claude sandbox:

```sh
GITSTACK_TEST_S3_ENDPOINT=https://<ACCOUNT_ID>.r2.cloudflarestorage.com \
GITSTACK_TEST_S3_ACCESS_KEY=<key id> GITSTACK_TEST_S3_SECRET_KEY=<secret> CI=1 \
go test ./internal/storage/objstore/ -count=1 -v \
  -run 'TestS3(Contract|ListPages|PrefixesAreSeparate|BucketRefusesDamagedBytes|BadCredentials)$'
```

What to look for:
- `PutIsWriteOnce` passing proves the 412.
- `TestS3BucketRefusesDamagedBytes` passing proves the provider refuses a body that does not match the signed payload hash. Its log also says whether the provider checks `x-amz-checksum-sha256`; that one is not required.
- If `PutIsWriteOnce` takes over about 10 s, the provider ignores `100-continue`.

**Tigris, Railway and AWS:** the suite also reads `GITSTACK_TEST_S3_BUCKET` (an existing bucket; it is never created, only listed), `GITSTACK_TEST_S3_REGION` and `GITSTACK_TEST_S3_PATH_STYLE`. Keep the credentials out of the command line and shell history: put them in `~/.config/gitstack/s3-test.env` (outside every checkout, so it can never be committed; `chmod 600`, or the run refuses it) and run `mage storage s3test`. For Tigris, a bucket created as Single-region `sjc` with a key limited to that bucket:

```sh
ENDPOINT=https://t3.storage.dev
BUCKET=gitstack-test
REGION=auto
PATH_STYLE=false
ACCESS_KEY=<key id>
SECRET_KEY=<secret>
```

`mage storage s3test` with no file, or with keys missing, prints this template.

Prod config needs no code change: `GITSTACK_OBJSTORE=s3://<bucket>/?path_style=false` with `AWS_ENDPOINT_URL_S3=https://t3.storage.dev` and `AWS_REGION=auto` (see `internal/storage/objstore/open.go`).

**Hand checks** (AWS CLI with `--endpoint-url`):
1. Ten parallel `put-object --if-none-match '*'` calls to one key: exactly one succeeds.
2. `head-object --checksum-mode ENABLED` returns `ChecksumSHA256`.
3. The write-only key gets AccessDenied on `delete-object`. On Tigris, also try the soft-delete purge.
4. Soft delete and restore. A 1-day `trash/` lifecycle rule empties it within 48 h.
5. From `railway ssh` into the service, time a presigned 100 MB GET for each finalist.

## Open questions only testing answers

- Does each provider refuse a mismatched payload hash and checksum? Only AWS documents it. Tigris, tested: payload hash yes, checksum header no.
- Is `If-None-Match: *` honored on Railway's endpoint, and on Tigris under concurrency?
- `100 Continue` behavior. Tigris, tested: a refused put returns quickly.
- Does Tigris accept `us-east-1` signing?
- Which Tigris location type does a Railway bucket get?
- Does a key without `s3:DeleteObjectVersion` stop a Tigris soft-delete purge? Production's app key, 2026-11-14: a plain `DeleteObject` and the soft-delete `ListObjectVersions` are both refused (403), so it cannot purge. 2026-11-14, after the key's policy gained `s3:DeleteObject` with `s3:DeleteObjectVersion` and `s3:DeleteBucket` denied: a `DeleteObject` succeeds (204, the file soft-deleted), while the purge (`DELETE ?versionId=` with `X-Tigris-Soft-Delete: true`), a plain versioned delete and the soft-delete listing are each refused (403). So the one app key can run the deleting jobs and still cannot remove what soft delete keeps; production turned its deletes on with it.
- Does `X-Tigris-Rename` reset last-modified? If it doesn't, `trash/` moves could be renames instead of copies.
- What is Tigris's single-PUT size limit?
- Real latency and throughput from Railway `sfo` to `sjc`, to R2 `wnam`, and to AWS us-west-1.
