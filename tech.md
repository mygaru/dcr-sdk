# dcr-sdk: technical reference

Building, configuring and sizing the SDK client. The protocol itself - Target,
Report, placements and billing - is described in [README.md](README.md).

- [Package Layout](#package-layout)
- [Regenerating protobuf code](#regenerating-protobuf-code)
- [Production setup](#production-setup)
- [Configuration](#configuration)
- [Throughput Sizing](#throughput-sizing)
- [Wire Contract](#wire-contract)

## Package Layout

<details>
<summary>Layout</summary>

```text
.
├── base/v1              # protobuf schemas
├── gen/base1            # generated protobuf Go code
├── cmd/proto-verify     # loads the generated descriptors (used by `make proto`)
├── cmd/qa-gateway       # HTTP/JSON gateway to the cloud for QA; see its README.md
├── pkg/contract         # low-level RPC wire contract
├── pkg/client           # sharded RPC client implementation
└── sdk.go               # public constructors
```

</details>

---

## Regenerating protobuf code

Install the pinned plugins once (`protoc` itself comes from your package
manager, e.g. `brew install protobuf`):

<details>
<summary>Command</summary>

```bash
make proto-tools
```

</details>

Then regenerate after any change to `base/v1/*.proto`:

<details>
<summary>Command</summary>

```bash
make proto
```

</details>

`make proto` runs `protoc` and then `make proto-verify`, which loads every
generated descriptor and fails the build if it does not parse. Commit the
regenerated `gen/base1/*.pb.go` together with the `.proto` change.

### Never hand-edit `gen/base1/*.pb.go`

`protoc` embeds the whole `FileDescriptorProto` into each generated file as the
`file_..._rawDesc` string. Every string inside it is **length-prefixed**, so a
search-and-replace that changes the number of bytes leaves the prefix pointing
past the end of the value. Such a file still compiles; it panics at package
init instead:

<details>
<summary>Output</summary>

```
panic: runtime error: slice bounds out of range [-4:]
    google.golang.org/protobuf/internal/filedesc.(*File).unmarshalSeed
    gen/base1.file_base_v1_common_proto_init()
```

</details>

This has broken every consumer of the SDK twice, in both directions - once by
lengthening the module path, once by shortening it. If a path inside generated
code has to change, change `option go_package` in the `.proto` and run
`make proto`.

### Why `go_package` names the public module path

`base/v1/*.proto` declares

<details>
<summary>Example</summary>

```proto
option go_package = "github.com/mygaru/dcr-sdk/gen/base1;base";
```

</details>

which is the **public mirror** path, not this repository's own module path. The
`sync_to_github` CI job mirrors the repo and rewrites the internal module path
to the public one with `sed` across every text file - which is exactly the
length-changing edit described above. Generating with the public path keeps the
internal path out of the descriptor, so the mirror has nothing to rewrite; the
job additionally excludes `*.pb.go` from the rewrite and fails if the internal
path shows up under `gen/` at all.

The Go import path is determined by the directory plus `go.mod`, not by
`go_package`, so this has no effect on internal consumers. `PROTO_GO_MODULE` in
the Makefile must stay in sync with this value.

---

## Production setup
Every connection is **mTLS**. The client certificate is provided by myGaru (the manager or the member zone); the cloud's server certificate is a public one, checked against the system roots.

### Certificate renewal

A client certificate is valid for a limited time, so the client renews it by itself: a week before it expires (`RenewBefore`, checked every `RenewCheckInterval`, 12 hours) it renews it at the myGaru CA (`CAURL`, `dcr.DefaultCAURL` by default) over mTLS with the current one, and switches its connections to the new one - no restart, no new client.

The SDK does not know where the application keeps its certificate, so saving the renewed one is the application's: `MTLSConfig.OnRenewed` is called with the new certificate and key, and only once it returns nil does the client start using them. That keeps what is on disk and what is in use the same: a restart loads the renewed certificate, and a renewal that could not be saved is not used - the current certificate stays, the error goes to `OnRenewError` (the standard log when nil) and the renewal is retried within an hour.

**Without `OnRenewed` nothing is renewed automatically**: a certificate renewed only in memory would be lost on the next restart, and the one left on disk would expire.

#### Option 1: the certificate is in two files - `SaveToFiles`

The usual case. `dcr.SaveToFiles(certPath, keyPath)` saves the renewed certificate and key over the files the application loaded them from: each file is replaced atomically (written beside it, then renamed), the key first, the key `0600`.

<details>
<summary>Example</summary>

```go
certPEM, _ := os.ReadFile(certPath)
keyPEM, _ := os.ReadFile(keyPath)

cli, err := dcr.NewWithMTLS(cfg, dcr.MTLSConfig{
    CertPEM:    certPEM,
    KeyPEM:     keyPEM,
    ServerName: "cloud.mygaru.com",
    OnRenewed:  dcr.SaveToFiles(certPath, keyPath),
})
```

</details>

The files must be writable by the process. `cmd/client-example` is a complete integration of this option:

<details>
<summary>Command</summary>

```sh
go run ./cmd/client-example -cert client.pem -key client-key.pem
```

</details>

#### Option 2: the certificate is kept elsewhere - your own `OnRenewed`

When the certificate does not live in plain files the application can write - a Kubernetes secret, Vault, a database, a config service - `OnRenewed` is a function of the application's own that stores the pair there:

<details>
<summary>Example</summary>

```go
cli, err := dcr.NewWithMTLS(cfg, dcr.MTLSConfig{
    CertPEM:    certPEM,
    KeyPEM:     keyPEM,
    ServerName: "cloud.mygaru.com",
    OnRenewed: func(certPEM, keyPEM []byte) error {
        // store both where the application loads its certificate from on start;
        // an error keeps the current certificate and retries later
        return secrets.Put(ctx, "dcr-client", certPEM, keyPEM)
    },
    OnRenewError: func(err error) {
        logger.Warn("dcr client certificate renewal failed", "err", err)
    },
})
```

</details>

`OnRenewed` should return only once the pair is durably stored, and return an error otherwise. The key is a new one on every renewal (the CA generates it), so the certificate and the key are always stored together.

#### Driving renewal yourself

An application that wants to decide when to renew can leave `OnRenewed` unset and use the steps directly, through `cli.CertProvider()`: `Fetch(ctx, caURL)` renews at the CA and returns the result without using it, `Update(cert, key)` validates it and makes new connections present it, and `cli.Reconnect(force)` moves the open connections onto it - gracefully, once each is idle, or at once with `force`. `Leaf()` tells when the current certificate expires.

Renewals are counted in `dcrRPCClientCertRenew{result="renewed|same|failed"}`.

---

## Configuration

The transport client is configured with `client.Configuration`.

<details>
<summary>Configuration</summary>

```go
type Configuration struct {
    // Comma-separated list of shard addresses.
    // By default: cloud.mygaru.com:7937
    Addrs string

    //Maximum allowed duration for a request.
    //If zero, a default timeout is used.
    MaxRequestDuration time.Duration

    //Maximum allowed time for establishing a TCP connection.
    //If zero, it falls back to `MaxRequestDuration`.
    MaxDialDuration    time.Duration

    // How often hostnames are re-resolved.
    // If zero, the default refresh interval is used.
    // If negative, periodic refresh is disabled.
    DNSRefreshInterval time.Duration

    // Maximum number of in-flight requests per underlying transport connection.
    // By default: 64.
    MaxPendingRequests int

    // Number of underlying transport connections per configured shard address.
    // By default: 48.
    MaximumSimultaneousConnections int

    // Connections per shard address that carry Report alone, and their
    // in-flight limit. By default: 6 and 256.
    ReportConnections        int
    ReportMaxPendingRequests int

    // How many times a Report that failed in transit is sent again, and the
    // pause before the first retry (doubled per retry, jittered).
    // By default: 3 and 50ms. A negative ReportRetries disables retries.
    ReportRetries      int
    ReportRetryBackoff time.Duration

    // Transport buffer sizes in bytes.
    ReadBufferSize  int
    WriteBufferSize int
}
```

</details>

---

## Throughput Sizing

The cloud processes the requests of one connection concurrently, so a connection carries many requests at once. What bounds a client is how many requests it can have **in flight** - sent and not yet answered:

<details>
<summary>Formula</summary>

```text
in_flight_capacity = shard_count * MaximumSimultaneousConnections * (MaxPendingRequests - 1)
```

</details>

A request beyond that capacity is not queued: it fails at once with `fastrpc.ErrPendingRequestsOverflow`. The capacity therefore has to cover the requests in flight at the client's peak (Little's law), with room for latency spikes:

<details>
<summary>Formula</summary>

```text
in_flight_needed = requests_per_second * p99_latency_seconds
in_flight_capacity >= 3 * in_flight_needed
```

</details>

The defaults - `MaximumSimultaneousConnections = 48`, `MaxPendingRequests = 64` - give about 3,000 requests in flight per shard address: 10 ms of 300,000 RPC/s.

When raising capacity, prefer `MaxPendingRequests` over more connections, and size the connection count on its own terms:

- **Per-connection throughput.** A connection is read and written by one goroutine on each side (TLS, compression and framing included). Keep it to a few thousand up to ~20,000 RPC/s: `MaximumSimultaneousConnections >= requests_per_second / 20,000`, doubled for headroom.
- **Spread over cloud nodes.** A TCP load balancer in front of several cloud nodes balances connections, not requests. Keep at least 4-8 connections per node behind it, and a multiple of the node count, so each node gets an even share.

Example: one client, 300,000 RPC/s, p99 3 ms, three cloud nodes behind one balancer address:

<details>
<summary>Formula</summary>

```text
in_flight_needed               = 300,000 * 0.003 = 900
MaximumSimultaneousConnections = 48              (16 per node, ~6,250 RPC/s each)
MaxPendingRequests             = 64              (capacity 48 * 63 = 3,024 >= 3 * 900)
```

</details>

### Report delivery

Report does not share connections with Target, Touch and Link: every shard address gets `ReportConnections` connections of its own, so a burst of Targets that fills its pool cannot fail a report with `ErrPendingRequestsOverflow`.

Report also does not fail fast:

- It takes a Report connection with a free in-flight slot. When every one is full, it waits for a slot, up to `MaxRequestDuration`.
- It sends a report that failed in transit again, up to `ReportRetries` times. Failed in transit means `NETWORK_ERROR` (no free slot, a timeout, a broken connection) or `SERVICE_UNAVAILABLE`. A retry is safe: the cloud answers a repeated report of a placement and event with `OK` and bills it once. Other status codes are the cloud's verdict on the report itself and are returned at once.

A report can therefore block its caller for several `MaxRequestDuration`s at worst. Retries are counted in `dcrRPCClientRetry{request="report"}`.

Real throughput also depends on server capacity, network latency, payload size, CPU and how much concurrency the application actually produces.

---

## Wire Contract

At the transport layer, each request carries:

- **request name / method identifier**
- **binary payload**

The payload itself is the protobuf-serialized request body.

The response contains:

- **status code**
- **binary payload**

The payload is protobuf-serialized response data when the status code is successful.

### Compression

Transport compression uses **Snappy**.

### Payload size limit

The transport layer includes a maximum payload size limit to protect the server and client from unexpectedly large frames.
