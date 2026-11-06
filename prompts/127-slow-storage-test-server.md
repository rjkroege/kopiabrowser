---
id: 127
title: "Local test storage server that simulates a slow cloud backend, with configurable slowness, for race tests in the VM"
status: done
priority: high
type: tooling
created: 2026-11-06
updated: 2026-11-06
tags: [testing, vm, storage, latency, tooling]
blocks: [124]
---

Terms as in design.md §0.

## Goal

A storage server on the VM guest that a kopia repo can live on, whose
slowness is configurable (per-request latency, bandwidth, both
directions), and changeable while a test runs. It makes commits take
as long as they do against the production cloud backend, so races
between commits show up in live runs instead of hiding inside a
sub-second upload.

Blocks [[124-subpath-slice-concurrent-commit-lost-update]]'s live test
(124 action A). Also used by [[126-rebase-before-commit-simplify-rebase]].

## Context

- `make vm-fixture` builds the fixture repo on filesystem storage
  (`/tmp/kopiabrowser-testrepo`). Uploads there take milliseconds, so the
  "read latest → save" window that 124 is about is almost never open
  long enough to hit.
- Production is S3-compatible cloud storage (B2, Storj via `cdnread`),
  where one commit can take minutes.
- design.md §8 limits the first version to `cdnread` and plain S3 with
  static keys (`RepositoryPolicy`), so the test server has to look like
  one of those to the Provider. Plain S3 is the straightforward fit.
- Provider.appex has `network.client`, so connecting to a server on
  `127.0.0.1` on the guest is allowed. kopia's S3 backend can turn off TLS
  (`--disable-tls`); check that `RepositoryPolicy` and the Keychain
  connection record accept that.
- The guest has no Xcode and doesn't build anything (123). A pure-Go
  server cross-compiles on the host (`GOOS=darwin GOARCH=arm64`) and
  deploys with the rest of `make vm-deploy`.

# How to: a local, filesystem-backed S3 with artificial latency and bandwidth limits

This guide shows how to run `gofakes3` as an S3-compatible server that stores
objects as plain files on disk, while simulating a slow or distant network so
you can test how S3 clients behave (timeouts, retries, progress reporting,
multipart tuning, parallelism, etc.).

- It is stored in ~/tools/_builds/gofakes3
- It is installed to `/usr/local/bin/gofakes3`

## 1. Build and install

From the repository root:

```sh
go install ./cmd/gofakes3
```

The binary is placed in `$(go env GOBIN)` (or `$(go env GOPATH)/bin` if
`GOBIN` is unset). Check it:

```sh
gofakes3 -h
```

## 2. Run with the filesystem backend

```sh
gofakes3 \
  -backend fs \
  -fs.path ./s3data \
  -fs.create \
  -initialbucket mybucket
```

- `-backend fs` stores data on disk. Each bucket is a directory under
  `<fs.path>/buckets/`, and each object is a regular file in it
  (e.g. `./s3data/buckets/mybucket/path/to/key`).
- `-fs.create` creates `./s3data` if it does not exist.
- Object metadata (content type, user metadata, etc.) is kept in
  `<fs.path>/metadata` by default; override with `-fs.meta <dir>`.
- `-initialbucket` creates a bucket at startup. Alternatively pass
  `-autobucket` to create buckets on first use.
- The server listens on `:9000` by default; change with `-host 127.0.0.1:9000`.

Avoid modifying files under `-fs.path` by hand while the server is running.

If you only want to expose a **single existing directory** as one bucket, use
the `directfs` backend instead:

```sh
gofakes3 -backend directfs -directfs.path ~/some/dir -directfs.bucket mybucket
```

## 3. Add latency and bandwidth constraints

| Flag | Meaning |
|---|---|
| `-latency <duration>` | Fixed delay before every request is handled, i.e. added time to first byte. Go duration syntax: `50ms`, `1.5s`. |
| `-latency.jitter <duration>` | Uniform random ± variation added to `-latency` (clamped at zero). `-latency 100ms -latency.jitter 30ms` gives 70–130 ms. |
| `-bandwidth.down <rate>` | Maximum rate for **response bodies** (downloads: `GetObject`, listings). |
| `-bandwidth.up <rate>` | Maximum rate for **request bodies** (uploads: `PutObject`, `UploadPart`). |
| `-bandwidth.shared` | Apply the bandwidth limits to all connections **combined** (like a single shared link). Without it, each request gets its own full allowance. |

Rates are per second. Accepted units (case-insensitive, optional `/s`):

- Decimal bytes: `B`, `K`/`KB`, `M`/`MB`, `G`/`GB` (powers of 1000)
- Binary bytes: `KiB`, `MiB`, `GiB` (powers of 1024)
- Bits: `Kbit`/`Kbps`, `Mbit`/`Mbps`, `Gbit`/`Gbps`
- A bare number is bytes per second.

Limits of `0` (the default) mean unlimited. When any shaping is active the
server logs it at startup, e.g.:

```
network shaping: latency=80ms jitter=20ms down=9.54MiB/s up=2.38MiB/s (per-request)
```

### Example profiles

Cross-region link (~80 ms RTT, 100 Mbit down / 20 Mbit up, shared):

```sh
gofakes3 -backend fs -fs.path ./s3data -fs.create -initialbucket mybucket \
  -latency 80ms -latency.jitter 20ms \
  -bandwidth.down 100Mbit -bandwidth.up 20Mbit -bandwidth.shared
```

Poor mobile / home connection:

```sh
gofakes3 -backend fs -fs.path ./s3data -fs.create -initialbucket mybucket \
  -latency 300ms -latency.jitter 150ms \
  -bandwidth.down 2Mbit -bandwidth.up 512Kbit -bandwidth.shared
```

Per-connection cap only (tests whether a client gains from parallel
multipart transfers — with `-bandwidth.shared` it would not):

```sh
gofakes3 -backend fs -fs.path ./s3data -fs.create -initialbucket mybucket \
  -bandwidth.down 5MB -bandwidth.up 5MB
```

Slow time-to-first-byte only (tests client timeouts with no throughput cap):

```sh
gofakes3 -backend fs -fs.path ./s3data -fs.create -initialbucket mybucket \
  -latency 10s
```

## 4. Point a client at it

`gofakes3` accepts any credentials, and uses path-style addressing by default
(`http://host:9000/bucket/key`). Use any non-empty access key / secret and any
region.

**curl** (quick timing check):

```sh
head -c 10000000 /dev/urandom > blob
curl -s -o /dev/null -w 'PUT %{time_total}s\n' -T blob http://localhost:9000/mybucket/blob
curl -s -o /dev/null -w 'GET %{time_total}s  ttfb=%{time_starttransfer}s\n' \
  http://localhost:9000/mybucket/blob
```

**AWS CLI:**

```sh
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test AWS_DEFAULT_REGION=us-east-1
aws --endpoint-url http://localhost:9000 s3 cp ./blob s3://mybucket/blob
aws --endpoint-url http://localhost:9000 s3 ls s3://mybucket/
```

**Go (aws-sdk-go-v2):**

```go
cfg, _ := config.LoadDefaultConfig(ctx,
    config.WithRegion("us-east-1"),
    config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
)
client := s3.NewFromConfig(cfg, func(o *s3.Options) {
    o.BaseEndpoint = aws.String("http://localhost:9000")
    o.UsePathStyle = true
})
```

**Python (boto3):**

```python
s3 = boto3.client("s3", endpoint_url="http://localhost:9000",
                  aws_access_key_id="test", aws_secret_access_key="test",
                  region_name="us-east-1")
```

**rclone** (`rclone.conf`):

```ini
[fake]
type = s3
provider = Other
endpoint = http://localhost:9000
access_key_id = test
secret_access_key = test
force_path_style = true
```

## 5. How the shaping behaves (and its limits)

- **Latency** is applied once per HTTP request, before the S3 handler runs.
  It shows up as time to first byte. Every request pays it, including `HEAD`,
  listings and each part of a multipart upload — so many small requests are
  penalized, just as on a real high-latency link. It is a server-side delay,
  not a true round-trip simulation: TCP handshakes and TLS are not slowed.
- **Download bandwidth** is enforced by pacing writes to the response in
  small chunks (about 50 ms worth of data each, 512 B–64 KiB) and flushing
  after each one, so clients see a steady stream rather than a burst at the end.
- **Upload bandwidth** is enforced by pacing how fast the server reads the
  request body. Because of kernel socket buffers, a client may see the first
  few hundred KB of an upload "sent" instantly before back-pressure kicks in;
  total transfer time is still governed by the limit.
- **Per-request vs shared:** by default each request has its own limiter, so
  N parallel transfers get N × the rate. `-bandwidth.shared` makes all
  uploads share one limit and all downloads share another.
- If a client disconnects or cancels during a delay or a throttled transfer,
  the server stops waiting immediately.
- Shaping applies to the whole server; there are no per-bucket or
  per-operation settings.

For packet loss, connection resets, or true RTT simulation, combine
`gofakes3` with a network-level tool such as Toxiproxy, `dnctl`/`pfctl`
(macOS) or `tc netem` (Linux).
