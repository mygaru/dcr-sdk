# Changelog

## Unreleased: placements and the per-rule payer

Target is now owned by the Service Gateway (SGW) of the client certificate and
declares the placements of a page. The payer moves to Report, where the winner
of each placement is known, and is named per rule as an SPA or a PI.

The cloud side of these changes ships separately; until it does, the cloud
keeps its current behaviour for fields it does not know.

### Breaking changes

- **`Match.Rule.payer` is removed** (field 4 reserved). Target names no payer.
- **`ReportRequest.Rule.payer` is replaced by `oneof payer { spa, pi }`**
  (fields 9 and 10; field 7 reserved). Every rule must set exactly one.
- **`ReportRequest.payer` is deprecated and ignored.** The reporting partner is
  the SGW of the client certificate.
- **The SDK no longer stamps payers.** `Target` sends the request as is.
  `Report` refuses a request with a rule that has neither `spa` nor `pi`, with
  `client.ErrorPayerRequired` and `INVALID_REQUEST`, and sends nothing; a `pi`
  that is not a UUID is refused too. Rules no longer inherit a request-level
  payer.

### Proto

| Message | Field | Change |
|---|---|---|
| `TargetRequest` | - | No payer or caller field: the SGW of the certificate owns the Target and pays for the OTP decryption |
| `Match.Rule` | `placement = 5` | **New.** The slot the rule is for, unique within one Target |
| `Match.Rule` | `payer = 4` | **Removed**, reserved |
| `Match.Rule` | `traffic_type = 1` | Now the traffic type of the placement; sets the price of its Reports |
| `ReportRequest` | `payer = 5` | **Deprecated**, ignored |
| `ReportRequest.Rule` | `placement = 8` | **New.** The `Match.Rule.placement` this rule reports on |
| `ReportRequest.Rule` | `oneof payer { string spa = 9; string pi = 10; }` | **New, required.** `spa` (primary): an SPA of the SGW, resolved by the cloud to the SPA's PI or its SP. `pi`: a myGaru Partner ID of a direct client linked to the SGW, for backward compatibility only |
| `ReportRequest.Rule` | `payer = 7` | **Removed**, reserved, so an old client's UUID is never read as an SPA or a PI |
| `ReportRequest.Rule` | `traffic_type = 1` | **Deprecated**: the price comes from the placement |
| `ReportRequest.Rule` | `LI = 5`, `CmpID = 6` | Unchanged; documented as written to billing |
| `RPCServerResponseCode` | `OUTDATED = 4` | Documented: the Target context of the `tracking_id` has expired (15 minutes by default); not billed, not to be retried |

### Cloud behaviour (documented in the README)

- Connections are mTLS only; the certificate CN names the SGW.
- A Report is accepted only from the SGW that sent the Target of its
  `tracking_id`.
- Segment access of the payer is checked in Report, after the fact. Target
  checks no access per payer.
- Reports are deduplicated by `tracking_id` + event + placement, rule by rule.
  A repeat is answered `OK` and not billed again.
- The OTP decryption is billed to the SGW, once per `tracking_id`, on its first
  billing event.
- The Target context lives 15 minutes by default; a Report after it has
  expired is answered `OUTDATED`. A different lifetime per SGW is agreed
  separately and is not part of the protocol.

### README

- Documents the 15-minute session lifetime.
- Adds use cases: slots rendered at once, lazy load with a retry, mixed traffic
  types, and the rejected Reports with their response codes.
- Marks `spa` as the primary payer and `pi` as backward compatibility only.
- Code blocks are collapsed by default.
- "Target/Report Flow" replaces the payer section: a sequence diagram of one
  session, what Target and Report do and do not do, how the SGW (certificate)
  and the SPA (Report rule) are identified, and who pays for what.
- Package layout, protobuf generation, production setup, configuration,
  throughput sizing and the wire contract move to `tech.md`.
- No longer describes how reports are routed between cloud nodes, the
  `TargetResponse.Identity` field or the `Ident` call: they are not part of the
  public protocol.

### Tools

- `cloud-check`: `-payer` is replaced by `-pi` (the partner of `-cert` by
  default) and `-spa`; the RPC Report rule names its payer through them.
- `test-cloud`: Target is accepted without a payer; a Report rule without `spa`
  or `pi` is refused with `INVALID_REQUEST`.

### Migrating

1. Drop `Payer` from every `Match.Rule`; set `Placement` instead, one per slot.
2. Drop `ReportRequest.Payer`.
3. On every `ReportRequest.Rule`, set `Placement` and one payer:
   `Payer: &base.ReportRequest_Rule_Spa{Spa: "..."}`, or, only to keep billing
   by partner UUID, `Payer: &base.ReportRequest_Rule_Pi{Pi: partnerID.String()}`.
4. Stop setting `ReportRequest.Rule.TrafficType`.
