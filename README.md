# dcr-sdk

`dcr-sdk` is a Go client SDK for communicating with the DCR RPC service.

It provides a lightweight RPC client built on top of a custom binary protocol and a pooled transport layer for high-throughput requests.

- [tech.md](tech.md) - package layout, regenerating protobuf code, production
  setup and certificate renewal, configuration, throughput sizing, the wire
  contract.
- [CHANGELOG.md](CHANGELOG.md) - changes to the protocol and the SDK.

## Features

- Go SDK for DCR RPC services
- Sharded client with round-robin request distribution
- Low-overhead binary protocol
- Snappy-compressed transport
- Built on top of `fastrpc`
- mTLS-only connections, authenticated by the client certificate
- Certificate handling (an example on how to handle certificates is in the `cmd/client-example/main.go` file).
- Request/response protobuf contracts

---

## Installation

<details>
<summary>Command</summary>

```bash
go get github.com/mygaru/dcr-sdk
```

</details>

---

## Public API

A client is created with one constructor, `NewWithMTLS(cfg, mtlsConfig)`, from
the PEM-encoded client certificate and key (`client.NewWithMTLS` is the same
function). Every connection is mTLS: the client certificate identifies the
caller, and its CN names the Service Gateway (SGW) the requests belong to.

<details>
<summary>Example</summary>

```go
cli, err := dcr.NewWithMTLS(&client.Configuration{
    Addrs: "cloud.mygaru.com:7937",
}, dcr.MTLSConfig{
    CertPEM:    certPEM, // may include the intermediate certificates
    KeyPEM:     keyPEM,
    ServerName: "cloud.mygaru.com",
})
```

</details>

The client certificate is validated at construction, so a certificate the cloud
would refuse fails `NewWithMTLS` rather than every dial. It is checked against the
myGaru CA the SDK carries (`client.MyGaruCAChain`, from
`http://ca.mygaru.com/ca-chain`), so a certificate issued by myGaru needs no CA
configuration; `MTLSConfig.ClientCertRoots` and `ClientCertIntermediates`
override it.

Building, configuring and sizing the client - certificate renewal, connection
pools, timeouts - is described in [tech.md](tech.md).

## Who is who

| Term | Meaning |
|---|---|
| **SGW** | Service Gateway: the platform that sends Target and Report (e.g. MGID). Named by the CN of its client certificate. |
| **SP** | Service Partner: a myGaru partner that works through an SGW (e.g. Global Digital). |
| **SPG** | Service Partner Gateway: the link of one SP to one SGW. |
| **SPA** | Service Partner Advertiser: an advertiser of an SP, as the SGW knows it (e.g. Coca Cola). It may have a PI of its own. |
| **PI** | Partner ID: a myGaru partner UUID - a direct client of myGaru. |
| **BE** | Billing event: `EVENT_TYPE_BILLING`. |
| **Placement** | One ad slot of a page (MGID: a widget slot). Declared in Target, named in every Report rule. |

## Target/Report Flow

### Who is identified, and who pays

- **The SGW is identified by its mTLS client certificate.** The CN of the
  certificate names the SGW; no request carries a partner id of the SGW, and
  nothing in a request can change who sent it. Target and Report of one session
  must come from the same SGW.
- **The SPA is the only other identifier in the protocol**, and it is named in
  Report only: `ReportRequest.Rule.spa`, per rule. (`pi`, a myGaru Partner ID,
  is accepted in its place for backward compatibility only.) Target names no
  payer: the winner of a placement is not known yet.
- **The SPA pays for the segments.** Every Report rule is billed to its SPA -
  resolved by the cloud to the SPA's PI, or to its SP when it has none - for
  each segment of the rule, times `events_count`, at the price of the
  placement's traffic type.
- **The SGW pays for the decryption.** When the Target carried an OTP, its
  decryption is billed to the SGW, once per `tracking_id`, on the first
  `EVENT_TYPE_BILLING` Report.

### One session

```mermaid
sequenceDiagram
    autonumber
    participant SGW as SGW (MGID)
    participant Cloud as DCR Cloud
    participant Billing

    SGW->>Cloud: mTLS handshake, client certificate (CN = SGW)
    SGW->>Cloud: Target: uids, context, placements 0..N with traffic type and segments
    Note over Cloud: identify the user (decrypt the OTP if any)<br/>check the segments of every placement<br/>keep the session for 15 minutes
    Cloud-->>SGW: tracking_id, a segment status per placement
    Note over SGW: auction per placement: the winner (SPA) is known now
    loop every placement that rendered (one Report or several)
        SGW->>Cloud: Report: tracking_id, event, rules {placement, spa, segment_ids, events_count, LI, CmpID}
        Note over Cloud: same SGW as the Target?<br/>placement and segments from the Target?<br/>SPA of this SGW, with access to the segments?<br/>placement not reported for this event yet?
        Cloud->>Billing: segments x events_count -> SPA, at the placement's price
        Cloud->>Billing: OTP decryption -> SGW (first BILLING Report only)
        Cloud-->>SGW: OK (a repeat: OK, not billed again)
    end
    Note over Cloud: 15 minutes later the session expires
    SGW->>Cloud: Report on the expired tracking_id
    Cloud-->>SGW: OUTDATED, nothing billed
```

### Target

What happens:

- the SGW is taken from the client certificate;
- the user is identified from `uids`; an OTP is decrypted (paid by the SGW once
  the session is billed);
- the segments of every placement are checked for the user, and a status per
  match rule is returned;
- the session is opened: the `tracking_id`, the SGW, and the placements with
  their traffic types and segments, kept for 15 minutes.

What does not happen:

- no payer is named or checked, and segment access is not checked per payer -
  the winner of a placement is not known yet;
- nothing is billed for the segments: a Target alone costs the SPA nothing.

### Report

What happens:

- the session of the `tracking_id` is found and its SGW compared with the
  certificate's;
- every rule is checked: its placement was declared in the Target, its
  segments were checked there for that placement, its SPA belongs to this SGW
  and has access to each segment;
- every rule is deduplicated on its own by `tracking_id` + event + placement;
- each new rule is billed to its SPA, with `LI` and `CmpID`; the first BILLING
  Report also bills the decryption to the SGW.

What does not happen:

- the traffic type is not taken from the Report: the placement's from Target
  sets the price;
- the user is not identified again, and no OTP is decrypted again;
- a duplicate placement is not billed again, and a rejected Report bills
  nothing.

A rule with neither `spa` nor `pi` fails the whole request locally with
`client.ErrorPayerRequired` and `INVALID_REQUEST` - nothing is sent.
`ReportRequest.payer` is deprecated and ignored.

<details>
<summary>Example</summary>

```go
resp, status, err := cli.Target(&base.TargetRequest{
    Uids: []*base.UID{{Id: deviceID, Type: base.UID_DEVICE_ID}},
    Match: []*base.Match_Rule{
        {Placement: 0, TrafficType: base.TrafficType_TRAFFIC_TYPE_NATIVE, SegmentIds: []uint32{1, 2}},
        {Placement: 1, TrafficType: base.TrafficType_TRAFFIC_TYPE_VIDEO, SegmentIds: []uint32{5}},
    },
})

status, err = cli.Report(&base.ReportRequest{
    TrackingId: resp.GetTrackingId(),
    Event:      base.EventType_EVENT_TYPE_BILLING,
    Rules: []*base.ReportRequest_Rule{
        {Placement: 0, EventsCount: 1, SegmentIds: []uint32{1}, LI: 501, CmpID: 11,
            Payer: &base.ReportRequest_Rule_Spa{Spa: "coca-cola"}},
        {Placement: 1, EventsCount: 1, SegmentIds: []uint32{5}, CmpID: 77,
            Payer: &base.ReportRequest_Rule_Spa{Spa: "acme"}},
    },
})
```

</details>

### Placements

Placements of one Target are independent: they may have different traffic
types, several may share one, and each may be won by a different payer. The
price of a Report rule is set by the traffic type of its placement in Target;
`ReportRequest.Rule.traffic_type` is deprecated.

A page that loads slots lazily (an infinite feed) sends a new Target per batch
of slots, or declares the placements it expects up front.

### Deduplication

Reports are deduplicated by **`tracking_id` + event + placement**. A Report of a
placement that was already reported for the event is answered `OK` and billed
nothing; the other rules of the same request are still processed, each rule on
its own. So a Report is safe to retry, and two placements won by the same
campaign are still two impressions.

Each Report of a placement has to name all its events (`events_count`) at
once: a second Report of the same placement and event is a duplicate.

### Billing

| What | Who pays | How much |
|---|---|---|
| Segments of a Report rule | the rule's SPA (its PI, else its SP); a `pi` when given instead | every segment in `segment_ids` x `events_count`, at the price of the placement's traffic type |
| OTP decryption | the SGW | once per `tracking_id`, on the first `EVENT_TYPE_BILLING` Report |

`LI` and `CmpID` are written to billing with the rule.

### Session lifetime

The cloud keeps the context of a Target for **15 minutes** by default: Report
it within that time. A Report that comes after the context has expired is
answered `OUTDATED` and billed nothing; do not retry it.

A different lifetime can be agreed for an SGW separately. It is not part of
the protocol.

## Use cases

The cases use one setup: the SGW is MGID; Global Digital is an SP linked to
MGID by an SPG; `coca-cola` is an SPA of Global Digital. A second advertiser,
Acme, is a direct myGaru client billed by its PI. Requests are shown in
protobuf text format; ids are illustrative.

### 1. Three slots rendered at once, one winner

Target declares the three slots of a widget as placements:

<details>
<summary>Example</summary>

```text
# TargetRequest from the MGID certificate
uids  { ... }
match { placement: 0  traffic_type: TRAFFIC_TYPE_NATIVE  segment_ids: [1, 2, 3, 4] }
match { placement: 1  traffic_type: TRAFFIC_TYPE_NATIVE  segment_ids: [1, 2, 3, 4] }
match { placement: 2  traffic_type: TRAFFIC_TYPE_NATIVE  segment_ids: [1, 2, 3, 4] }
# TargetResponse: tracking_id "t-100", segments 1-4 OK on every placement
```

</details>

All three ads belong to Coca Cola campaigns, so one Report carries three rules
with the same SPA:

<details>
<summary>Example</summary>

```text
# ReportRequest from the MGID certificate
tracking_id: "t-100"
event: EVENT_TYPE_BILLING
rules { placement: 0  spa: "coca-cola"  segment_ids: [1, 3]  events_count: 1  LI: 501  CmpID: 11 }
rules { placement: 1  spa: "coca-cola"  segment_ids: [1, 3]  events_count: 1  LI: 501  CmpID: 11 }
rules { placement: 2  spa: "coca-cola"  segment_ids: [1, 4]  events_count: 1  LI: 502  CmpID: 12 }
# OK. The cloud resolves coca-cola -> Global Digital SPG -> the SPA's PI if set,
# else SP Global Digital.
# Billed: segments 1, 3 twice and 1, 4 once to that partner, at the NATIVE price;
# the OTP decryption, if any, to MGID.
```

</details>

Placements 0 and 1 have the same campaign and segments, and are still two
billed impressions: the dedup key is the placement, not the campaign.

### 2. Lazy load, different winners, a retry

Same Target as case 1. The slots render one by one and are won by different
advertisers; each is reported when it renders:

<details>
<summary>Example</summary>

```text
# First slot renders, won by Coca Cola
tracking_id: "t-100"  event: EVENT_TYPE_BILLING
rules { placement: 0  spa: "coca-cola"  segment_ids: [1, 3]  events_count: 1  CmpID: 11 }
# OK, billed to Coca Cola's payer

# Second slot renders, won by Acme, billed by PI
tracking_id: "t-100"  event: EVENT_TYPE_BILLING
rules { placement: 1  pi: "7f1c...-acme"  segment_ids: [2]  events_count: 1  CmpID: 77 }
# OK, billed to Acme

# The same request again after a timeout
tracking_id: "t-100"  event: EVENT_TYPE_BILLING
rules { placement: 1  pi: "7f1c...-acme"  segment_ids: [2]  events_count: 1  CmpID: 77 }
# OK, not billed: placement 1 is already reported for EVENT_TYPE_BILLING
```

</details>

Placement 2 never rendered and is never reported, so it is never billed. All
Reports have to arrive within the session lifetime of the Target (15 minutes by
default); for a longer feed, send a new Target per batch of slots.

### 3. Different traffic types in one widget

<details>
<summary>Example</summary>

```text
# TargetRequest
match { placement: 0  traffic_type: TRAFFIC_TYPE_NATIVE  segment_ids: [1, 2] }
match { placement: 1  traffic_type: TRAFFIC_TYPE_VIDEO   segment_ids: [5] }

# ReportRequest: both slots in one call
tracking_id: "t-200"  event: EVENT_TYPE_BILLING
rules { placement: 0  spa: "coca-cola"    segment_ids: [1]  events_count: 1 }
rules { placement: 1  pi: "7f1c...-acme"  segment_ids: [5]  events_count: 1 }
# OK: placement 0 billed at the NATIVE price, placement 1 at the VIDEO price
```

</details>

The Report names no traffic type: the price comes from the placement.

### 4. Rejected Reports

| Report | Response | Why |
|---|---|---|
| `placement: 3` for `t-100` | `INVALID_REQUEST` | Target had no placement 3 |
| `placement: 0`, `segment_ids: [5]` for `t-100` | `INVALID_REQUEST` | Segment 5 was not checked on placement 0 |
| A rule with neither `spa` nor `pi` | `INVALID_REQUEST` | The payer is required; the SDK refuses it before sending |
| `spa: "pepsi"`, not an SPA of MGID | `UNAUTHORIZED` | SPAs are resolved only within the calling SGW |
| `pi` of a client not linked to MGID | `UNAUTHORIZED` | MGID cannot bill clients it does not serve |
| `t-100` sent from another SGW's certificate | `UNAUTHORIZED` | Only the SGW that made the Target can report it |
| `t-100` after the session lifetime | `OUTDATED` | The session is closed; nothing is billed |

---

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

`Target` returns a 16-byte `TrackingId` needed for subsequent event reporting (via `Report` method), and a status per match rule in `Match`.

<details>
<summary>Example</summary>

```go
resp, status, err := cli.Target(req)
```

</details>

Example:

<details>
<summary>Example</summary>

```go
req := &base.TargetRequest{
   Uids: []*base.UID{
      {Id: []byte("SOME_OTP_HERE"), Type: base.UID_OTP},
      {Id: []byte("019d2555-7874-7e9d-a284-9b45a0b2f165"), Type: base.UID_DEVICE_ID},
      {Id: []byte("AAABBBCCCDDDEEE"), Type: base.UID_EXTERNAL_UID, Source: "partner.example"},
   },
   // Placements of the page and the segments to check for each
   Match: []*base.Match_Rule{
      {Placement: 0, TrafficType: base.TrafficType_TRAFFIC_TYPE_DISPLAY, SegmentIds: []uint32{1, 2, 3}},
      {Placement: 1, TrafficType: base.TrafficType_TRAFFIC_TYPE_VIDEO, SegmentIds: []uint32{4, 5}},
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

</details>

### `Report`

`Report` is used to submit event information back to the DCR service.

Typical use cases:

- impression reporting
- click reporting
- delivery accounting
- billing/statistics input

<details>
<summary>Example</summary>

```go
status, err := cli.Report(req)
```

</details>

Example:

<details>
<summary>Example</summary>

```go
req := &base.ReportRequest{
   TrackingId: targetResp.GetTrackingId(),
   Event:      base.EventType_EVENT_TYPE_IMPRESSION,
   Rules: []*base.ReportRequest_Rule{
    {
        // Placement of the Target this rule reports on; it sets the price
        Placement: 0,

        // Who is billed: exactly one of Spa or Pi
        Payer: &base.ReportRequest_Rule_Spa{Spa: "coca-cola"},

        // Amount of events, aka Impressions
        EventsCount: 1,
        // List of segments used to make the decision
        SegmentIds: []uint32{1, 2, 3},

        // Advertiser line item and campaign, written to billing
        LI:    501,
        CmpID: 11,
    },
   },
}
status, err := cli.Report(req)
if err != nil {
    panic(err)
}

if status == base.RPCServerResponseCode_NETWORK_ERROR {
   // The request can be resubmitted if the error is network related.
   // The operation is idempotent per placement and event.
}
```

</details>

| Status | Meaning |
|---|---|
| `OK` | accepted, including a duplicate of a placement already reported for the event |
| `INVALID_REQUEST` | a rule without a payer, an unknown placement, or a segment not checked in Target for the placement |
| `UNAUTHORIZED` | the Report comes from another SGW than the Target, the payer is not linked to the SGW, or it has no access to a segment |
| `OUTDATED` | the Target context has expired; not billed, do not retry |
| `SERVICE_UNAVAILABLE`, `NETWORK_ERROR` | not processed; the SDK retries, and a retry is safe |

## Protocol Overview

The SDK uses a custom binary RPC protocol over mTLS (TLS over TCP, with a client certificate).

### Transport characteristics

- TCP-based
- mTLS with a myGaru client certificate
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

### Important distinction

- `error != nil` usually means transport, timeout, marshal/unmarshal, or low-level RPC failure
- `status != OK` means the request reached the server, but the server returned a non-success application status
