# dcr-sdk

`dcr-sdk` is a Go client SDK for communicating with the DCR RPC service.

It provides a lightweight RPC client built on top of a custom binary protocol and a pooled transport layer for high-throughput requests.

## Features

- Go SDK for DCR RPC services
- Sharded client with round-robin request distribution
- Low-overhead binary protocol
- Snappy-compressed transport
- Built on top of `fastrpc`
- mTLS support for production environments
- Certificate handling (an example on how to handle certificates is in the `cmd/client-example/main.go` file).
- Request/response protobuf contracts

---

## Installation

```bash
go get github.com/mygaru/dcr-sdk
```

---

## Package Layout

```text
.
├── base/v1              # protobuf schemas
├── gen/base1            # generated protobuf Go code
├── cmd/proto-verify     # loads the generated descriptors (used by `make proto`)
├── pkg/contract         # low-level RPC wire contract
├── pkg/client           # sharded RPC client implementation
└── sdk.go               # public constructors
```

---

## Regenerating protobuf code

Install the pinned plugins once (`protoc` itself comes from your package
manager, e.g. `brew install protobuf`):

```bash
make proto-tools
```

Then regenerate after any change to `base/v1/*.proto`:

```bash
make proto
```

`make proto` runs `protoc` and then `make proto-verify`, which loads every
generated descriptor and fails the build if it does not parse. Commit the
regenerated `gen/base1/*.pb.go` together with the `.proto` change.

### Never hand-edit `gen/base1/*.pb.go`

`protoc` embeds the whole `FileDescriptorProto` into each generated file as the
`file_..._rawDesc` string. Every string inside it is **length-prefixed**, so a
search-and-replace that changes the number of bytes leaves the prefix pointing
past the end of the value. Such a file still compiles; it panics at package
init instead:

```
panic: runtime error: slice bounds out of range [-4:]
    google.golang.org/protobuf/internal/filedesc.(*File).unmarshalSeed
    gen/base1.file_base_v1_common_proto_init()
```

This has broken every consumer of the SDK twice, in both directions - once by
lengthening the module path, once by shortening it. If a path inside generated
code has to change, change `option go_package` in the `.proto` and run
`make proto`.

### Why `go_package` names the public module path

`base/v1/*.proto` declares

```proto
option go_package = "github.com/mygaru/dcr-sdk/gen/base1;base";
```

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

## Public API

A client is created with one constructor, `NewWithMTLS(cfg, mtlsConfig)`, from
the PEM-encoded client certificate and key (`client.NewWithMTLS` is the same
function). The cloud accepts mTLS connections only: there is no plaintext or
token-authenticated client any more.

```go
cli, err := dcr.NewWithMTLS(&client.Configuration{
    Addrs: "cloud.mygaru.com:7937",
}, dcr.MTLSConfig{
    CertPEM:    certPEM, // may include the intermediate certificates
    KeyPEM:     keyPEM,
    ServerName: "cloud.mygaru.com",
})
```

The client certificate is validated at construction, so a certificate the cloud
would refuse fails `NewWithMTLS` rather than every dial. It is checked against the
myGaru CA the SDK carries (`client.MyGaruCAChain`, from
`http://ca.mygaru.com/ca-chain`), so a certificate issued by myGaru needs no CA
configuration; `MTLSConfig.ClientCertRoots` and `ClientCertIntermediates`
override it.

## Payer identity

**`Match.Rule.payer` / `ReportRequest.Rule.payer` — who is billed.** Segment
access is evaluated against it and touches are billed to it, so one request can
cover several clients. This is where the payer lives for a Target: the request
itself has none.

**`ReportRequest.payer` — who is reporting.** A report has a single one. It must
be a partner that took part in the Target that produced the tracking id, it pays
for the OTP decryption, and it is billed for report rules that name no client of
their own.

A report rule that leaves the payer empty falls back to `ReportRequest.payer`;
a Target match rule has nothing to fall back to. If nothing resolves, the call
fails locally with
`client.ErrorPayerRequired` and `INVALID_REQUEST` - nothing is sent.

```go
resp, status, err := cli.Target(&base.TargetRequest{
    Uids: []*base.UID{{Id: deviceID, Type: base.UID_DEVICE_ID}},
    Match: []*base.Match_Rule{
        {TrafficType: ..., SegmentIds: []uint32{1}, Payer: clientA.String()},
        {TrafficType: ..., SegmentIds: []uint32{2}, Payer: clientB.String()},
    },
})

status, err = cli.Report(&base.ReportRequest{
    Payer:      clientA.String(),        // took part in the Target above
    TrackingId: resp.GetTrackingId(),
    Event:      base.EventType_EVENT_TYPE_IMPRESSION,
    Rules: []*base.ReportRequest_Rule{
        {TrafficType: ..., EventsCount: 1, SegmentIds: []uint32{1}, Payer: clientA.String()},
        {TrafficType: ..., EventsCount: 2, SegmentIds: []uint32{2}, Payer: clientB.String()},
    },
})
```

A rule that names a payer **keeps** it - the fallback never overwrites it,
otherwise a mixed request would silently collapse onto one client. A rule naming
an unknown or malformed partner fails the whole request rather than leaving part
of it billed.

### Reports are not routed by the client

A report is sent over any open connection. The origin node id is encoded in the
tracking id and the cloud forwards a report that lands on another node to the one
holding the matching request context, so the client does not need to know - and
must not guess - which node that is.

Earlier versions tried to pick the connection themselves from a per-address node
id. Behind a load balancer one address serves several nodes, so that id could
never represent them: most reports were refused locally with
`unknown server for tracking id` even though they were perfectly valid.
`IsValidTrackingID` is now only a format check for the same reason.

### Only a participant may report

The cloud records the set of partners that took part in a Target and accepts a
report only from one of them. Two consequences worth knowing:

- a Target that carries **no match rules** names nobody, so it needs no payer at
  all - but its tracking id can never be reported against;
- to report against a tracking id, name that payer on at least one match rule of
  the Target that created it.

### Why it replaced connection authentication

The identity used to be established once per TCP connection with a
`contract.Auth` handshake and then kept in the server's memory for that
connection. fastrpc re-dials transparently, so a connection could be replaced
between the SDK's auth check and the actual write; the request then landed on a
fresh, unauthenticated connection and came back as
`UNAUTHORIZED: payer identity is missing` even though it was valid. Every
reconnect - idle timeout, load-balancer reset, DNS rebalance - produced such
failures.

A request that carries its payer cannot lose it to a reconnect, so the SDK no
longer authenticates connections at all. The connection itself is authenticated
by the partner's client certificate (mTLS), and `Configuration.JwtToken`,
`Configuration.DisableAuth` and `client.ErrorUnauthorized` are gone.

---

## Production setup
Production connections require **mTLS**. The client certificate is provided by myGaru (the manager or the member zone); the cloud's server certificate is a public one, checked against the system roots.

### Certificate renewal

A client certificate is valid for a limited time, so the client renews it by itself: a week before it expires (`RenewBefore`, checked every `RenewCheckInterval`, 12 hours) it renews it at the myGaru CA (`CAURL`, `dcr.DefaultCAURL` by default) over mTLS with the current one, and switches its connections to the new one - no restart, no new client.

The SDK does not know where the application keeps its certificate, so saving the renewed one is the application's: `MTLSConfig.OnRenewed` is called with the new certificate and key, and only once it returns nil does the client start using them. That keeps what is on disk and what is in use the same: a restart loads the renewed certificate, and a renewal that could not be saved is not used - the current certificate stays, the error goes to `OnRenewError` (the standard log when nil) and the renewal is retried within an hour.

**Without `OnRenewed` nothing is renewed automatically**: a certificate renewed only in memory would be lost on the next restart, and the one left on disk would expire.

#### Option 1: the certificate is in two files - `SaveToFiles`

The usual case. `dcr.SaveToFiles(certPath, keyPath)` saves the renewed certificate and key over the files the application loaded them from: each file is replaced atomically (written beside it, then renamed), the key first, the key `0600`.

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

The files must be writable by the process. `cmd/client-example` is a complete integration of this option:

```sh
go run ./cmd/client-example -cert client.pem -key client-key.pem
```

#### Option 2: the certificate is kept elsewhere - your own `OnRenewed`

When the certificate does not live in plain files the application can write - a Kubernetes secret, Vault, a database, a config service - `OnRenewed` is a function of the application's own that stores the pair there:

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

`OnRenewed` should return only once the pair is durably stored, and return an error otherwise. The key is a new one on every renewal (the CA generates it), so the certificate and the key are always stored together.

#### Driving renewal yourself

An application that wants to decide when to renew can leave `OnRenewed` unset and use the steps directly, through `cli.CertProvider()`: `Fetch(ctx, caURL)` renews at the CA and returns the result without using it, `Update(cert, key)` validates it and makes new connections present it, and `cli.Reconnect(force)` moves the open connections onto it - gracefully, once each is idle, or at once with `force`. `Leaf()` tells when the current certificate expires.

Renewals are counted in `dcrRPCClientCertRenew{result="renewed|same|failed"}`.

## Configuration

The transport client is configured with `client.Configuration`.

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

## Throughput Sizing

The cloud processes the requests of one connection concurrently, so a connection carries many requests at once. What bounds a client is how many requests it can have **in flight** - sent and not yet answered:

```text
in_flight_capacity = shard_count * MaximumSimultaneousConnections * (MaxPendingRequests - 1)
```

A request beyond that capacity is not queued: it fails at once with `fastrpc.ErrPendingRequestsOverflow`. The capacity therefore has to cover the requests in flight at the client's peak (Little's law), with room for latency spikes:

```text
in_flight_needed = requests_per_second * p99_latency_seconds
in_flight_capacity >= 3 * in_flight_needed
```

The defaults - `MaximumSimultaneousConnections = 48`, `MaxPendingRequests = 64` - give about 3,000 requests in flight per shard address: 10 ms of 300,000 RPC/s.

When raising capacity, prefer `MaxPendingRequests` over more connections, and size the connection count on its own terms:

- **Per-connection throughput.** A connection is read and written by one goroutine on each side (TLS, compression and framing included). Keep it to a few thousand up to ~20,000 RPC/s: `MaximumSimultaneousConnections >= requests_per_second / 20,000`, doubled for headroom.
- **Spread over cloud nodes.** A TCP load balancer in front of several cloud nodes balances connections, not requests. Keep at least 4-8 connections per node behind it, and a multiple of the node count, so each node gets an even share.

Example: one client, 300,000 RPC/s, p99 3 ms, three cloud nodes behind one balancer address:

```text
in_flight_needed               = 300,000 * 0.003 = 900
MaximumSimultaneousConnections = 48              (16 per node, ~6,250 RPC/s each)
MaxPendingRequests             = 64              (capacity 48 * 63 = 3,024 >= 3 * 900)
```

### Report delivery

Report does not share connections with Target, Touch and Link: every shard address gets `ReportConnections` connections of its own, so a burst of Targets that fills its pool cannot fail a report with `ErrPendingRequestsOverflow`.

Report also does not fail fast:

- It takes a Report connection with a free in-flight slot. When every one is full, it waits for a slot, up to `MaxRequestDuration`.
- It sends a report that failed in transit again, up to `ReportRetries` times. Failed in transit means `NETWORK_ERROR` (no free slot, a timeout, a broken connection) or `SERVICE_UNAVAILABLE`. A retry is safe: the cloud answers a repeated report of an event with `OK` and bills it once. Other status codes are the cloud's verdict on the report itself and are returned at once.

A report can therefore block its caller for several `MaxRequestDuration`s at worst. Retries are counted in `dcrRPCClientRetry{request="report"}`.

Real throughput also depends on server capacity, network latency, payload size, CPU and how much concurrency the application actually produces.

## Main RPC Methods

The SDK client (`*client.ShardedClient`) exposes two primary methods: `Target` and `Report`.

### `Target`

`Target` is the main request used by a third-party platform to:

- check whether the user belongs to one or more target segments
- validate frequency capping
- determine matching quality / identification quality

> **Note on Frequency Capping:** Frequency capping parameters in `TargetRequest` (`Frequency` field) are **currently not implemented on the backend side**. Passing frequency rules will be safely ignored by the server at this time.

An `EXTERNAL_UID` names its `Source`: the id space it belongs to, i.e. who
issued the uid, not who sends it. The same string from two sources is two
different users. A uid without a source is taken as `adtelligent.com`. `Source`
is ignored for every other identifier type.

`Target` returns a 16-byte `TrackingId` needed for subsequent event reporting (via `Report` method)

```go
resp, status, err := cli.Target(req)
```

Example:

```go
req := &base.TargetRequest{
   Uids: []*base.UID{
      {Id: []byte("SOME_OTP_HERE"), Type: base.UID_OTP},
      {Id: []byte("019d2555-7874-7e9d-a284-9b45a0b2f165"), Type: base.UID_DEVICE_ID},
      {Id: []byte("AAABBBCCCDDDEEE"), Type: base.UID_EXTERNAL_UID, Source: "partner.example"},
   },
   // List of segments to be checked
   Match: []*base.Match_Rule{
      {TrafficType: base.TrafficType_TRAFFIC_TYPE_DISPLAY, SegmentIds: []uint32{1, 2, 3}},
      {TrafficType: base.TrafficType_TRAFFIC_TYPE_VIDEO, SegmentIds: []uint32{4, 5}},
   },
   // List of frequency keys to be checked;
   // Modes for operating the cap
   // - CAP_MODE_CAPPING = 0;  Increment frequency cap upon event
   // - CAP_MODE_FREEZE = 1;  Apply freeze and wait for an event

   Frequency: []*base.Frequency_Rule{
      {Key: 429496729345, Limit: &base.Frequency_Limit{AdsPerUser: 10, Period: 1, Mode: base.CAP_MODE_FREEZE, PeriodType:base.Frequency_Limit_TYPE_WEEK}},
      {Key: 429412463295, Limit: &base.Frequency_Limit{AdsPerUser: 1, Period: 1, PeriodType:base.Frequency_Limit_TYPE_MINUTE}},
   },

   Context: &base.Context{
      Ip: []byte("127.0.0.1"),
      Ua: []byte("MY USER AGENT HERE"),
      Url: []byte("https://www.site1.com"),
      Referrer: []byte("https://www.site2.com"),
   },
}

resp, status, err := cli.Target(req)
if err != nil {
    panic(err)
}

if status != base.RPCServerResponseCode_OK {
    panic(status.String())
}

fmt.Printf("tracking_id=%s\n", resp.GetTrackingId())
fmt.Printf("match=%v\n", resp.GetMatch())
fmt.Printf("frequency=%v\n", resp.GetFrequency())
```

#### `Identity`

A client certificate granted `Ident` also gets the user of the Target in
`TargetResponse.Identity`, the same `TouchResponse` that `Touch` answers, so it
needs no separate `Ident` call. For everyone else `Identity` is unset.

| Field | Meaning |
|---|---|
| `UserId` | the user's id (PUID) encrypted for the partner of the client certificate, the value `Ident` returns for this tracking id; empty when no user was identified |
| `Accuracy` | `Reliable` when the user was carried by the request or restored from an identifier linked to this user alone; `Ambiguous` when no user was identified or the identifier is linked to several users and one of them was taken |
| `Source` | how the user was identified: `SOURCE_OTP`, `SOURCE_PARTNER_UID`, `SOURCE_RESTORED` (looked up in the Identity Graph from a device id or an external uid), or `SOURCE_NONE` |
| `Label` | the name of the telecom the user is a subscriber of; `unknown` when it is not known |

```go
if id := resp.GetIdentity(); id != nil {
    fmt.Printf("user_id=%x source=%s accuracy=%s telecom=%s\n",
        id.GetUserId(), id.GetSource(), id.GetAccuracy(), id.GetLabel())
}
```

### `Ident`

`Ident` turns the tracking id of a Target into the user's id (PUID) for the
caller: the user that Target identified, encrypted for the partner of the client
certificate. It is for internal use, and the cloud grants it per client
certificate; any other caller gets `FORBIDDEN`.

```go
resp, status, err := cli.Ident(&base.IdentRequest{
    TrackingId: targetResp.GetTrackingId(),
})
```

| Outcome | Status | `UserId` |
|---|---|---|
| the Target identified a user | `OK` | the PUID for the caller |
| the session is gone, or the Target identified no user | `OK` | empty |
| missing or malformed tracking id | `INVALID_REQUEST` | - |
| the cloud node that served the Target could not be asked | `SERVICE_UNAVAILABLE` | - |

The cloud keeps a Target's session for a limited time, so call `Ident` soon
after the Target.

---

### `Report`

`Report` is used to submit event information back to the DCR service.

Typical use cases:

- impression reporting
- click reporting
- delivery accounting
- billing/statistics input

```go
status, err := cli.Report(req)
```

Example:

```go
req := &base.ReportRequest{
   TrackingId: []byte("0CA45E006B041868I1"),
   Event:      base.EventType_EVENT_TYPE_IMPRESSION,
   Rules: []*base.ReportRequest_Rule{
    {
        // Traffic type used for pricing
        TrafficType: base.TrafficType_TRAFFIC_TYPE_VIDEO, 
        
        // Amount of events, aka Impressions
        EventsCount: 1, 
        // List of segments used to make the decision
        SegmentIds: []uint32{1,2,3}, 
        
        // List of keys used to make the decision and which need to be increased
        Frequency: []uint64{429496729345}},
   },
}
status, err := cli.Report(req)
if err != nil {
    panic(err)
}

if status == base.RPCServerResponseCode_NETWORK_ERROR {
   // The request can be resubmitted if the error is network related. 
   // The operation is idempotent.
}
```


## Protocol Overview

The SDK uses a custom binary RPC protocol over TCP.

### Transport characteristics

- TCP-based
- request/response protocol
- protobuf payloads
- Snappy compression
- fixed wire envelope
- request type identified by numeric RPC register
- maximum payload protection limit

### Request flow

1. A protobuf request is marshaled into bytes
2. The request is wrapped into an internal transport envelope
3. The envelope contains the RPC method identifier
4. The payload is sent via `fastrpc`
5. The server returns a response envelope with:
    - status code
    - optional response payload
6. If the status code is `OK`, the payload is unmarshaled into a protobuf response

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

---

 
### Important distinction

- `error != nil` usually means transport, timeout, marshal/unmarshal, or low-level RPC failure
- `status != OK` means the request reached the server, but the server returned a non-success application status

---


## Error Cases

Typical error sources include:

- TCP dial failure
- request timeout
- pending requests overflow
- invalid server response
- protobuf marshal failure
- protobuf unmarshal failure
- non-OK application response

A standard calling pattern should always check both `error` and `status`.
