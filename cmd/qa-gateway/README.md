# qa-gateway

`qa-gateway` lets QA call the DCR cloud from any language. It is a small HTTP
server in front of the SDK: it holds one client certificate, dials one cloud,
and turns each RPC method into an HTTP endpoint that takes and returns JSON.

C#, Python, curl and anything else that speaks HTTP can use it. Nothing needs
to implement the RPC wire protocol, mTLS or certificate renewal.

- [Who runs it and where](#who-runs-it-and-where)
- [Build](#build)
- [Run](#run)
- [Endpoints](#endpoints)
- [Answers and HTTP status](#answers-and-http-status)
- [Calling it](#calling-it)
- [Environments](#environments)
- [Certificates](#certificates)
- [Tests](#tests)
- [Troubleshooting](#troubleshooting)
- [Layout](#layout)

---

## Who runs it and where

Run the gateway on the machine of the person who tests, or on a test host that
only the QA team can reach. Do not put it on a shared network.

The gateway sends **its own** client certificate and key to the cloud. Anyone who
can send it a request acts as the certificate's SGW. The gateway protects itself
with a bearer token, but the token is only as safe as its holders.

**Production is real.** A `Report` on `prod` writes billing events and bills the
payer named in its rules. The gateway does not stop that. Before a test sends a
`Report` to production, agree on it with the team that owns the billing.

---

## Build

Requires Go 1.26.2 (the version in `go.mod`).

```bash
cd mygaru-sdk
go build -o bin/qa-gateway ./cmd/qa-gateway
```

Or run it straight from the source with `go run ./cmd/qa-gateway ...`.

---

## Run

You need:

- a client certificate and its key in PEM files (`-cert`, `-key`), issued by
  myGaru for the SGW that QA acts as. The intermediate certificates may follow
  the leaf in the same file;
- a token of your choice, in the environment variable `QA_GATEWAY_TOKEN`.

```bash
export QA_GATEWAY_TOKEN="$(openssl rand -hex 32)"

bin/qa-gateway \
  -profile prod \
  -addr cloud.mygaru.com:7937 \
  -cert ./certs/client.pem \
  -key ./certs/client-key.pem \
  -listen 127.0.0.1:8080
```

A successful start logs one line:

```text
qa-gateway: profile=prod cloud=cloud.mygaru.com:7937 serverName=cloud.mygaru.com listen=127.0.0.1:8080
```

The gateway refuses to start without `-profile`, `-cert`, `-key` or
`QA_GATEWAY_TOKEN`. It also refuses a certificate that the cloud would not
accept, before it dials anything. That refusal names the CA to pass in
`-clientCA` when the certificate was not issued by the myGaru CA.

### Flags

| Flag | Default | Meaning |
|---|---|---|
| `-profile` | required | Name of the environment, e.g. `prod` or `stage`. Shown in `/healthz` and in the log. |
| `-listen` | `127.0.0.1:8080` | Address of the HTTP server. A non-loopback address prints a warning. |
| `-addr` | `cloud.mygaru.com:7937` | DCR cloud RPC address (`host:port`). |
| `-serverName` | host of `-addr` | Name the cloud's server certificate is verified for. |
| `-serverCA` | system roots | PEM CA that verifies the cloud's server certificate. |
| `-clientCA` | the myGaru CA in the SDK | PEM CA the client certificate is checked against. |
| `-cert` | required | PEM client certificate. |
| `-key` | required | PEM private key of `-cert`. |
| `-timeout` | `5s` | Dial and request timeout. |

Environment:

| Variable | Meaning |
|---|---|
| `QA_GATEWAY_TOKEN` | Bearer token every `/v1` request must send. Required. |

The gateway stops on `Ctrl+C` or `SIGTERM`, and waits up to 10 seconds for
requests in flight.

---

## Endpoints

| Method and path | RPC | Request | Response |
|---|---|---|---|
| `GET /healthz` | - | - | `{"status":"ok","profile":"prod"}`. No token needed. |
| `POST /v1/target` | Target | `TargetRequest` | `TargetResponse`: tracking id, match results, identity |
| `POST /v1/report` | Report | `ReportRequest` | Code only |
| `POST /v1/touch` | Touch | `TouchRequest` | `TouchResponse` |
| `POST /v1/link` | Link | `LinkRequest` | Code only |
| `POST /v1/ident` | Ident | `IdentRequest` | `IdentResponse` |

Each `/v1` endpoint needs the header `Authorization: Bearer <token>`.

Bodies are the protobuf messages in **protojson** (the standard JSON mapping of
protobuf). The field names are lowerCamelCase, as in the Go `json` mapping:

- `bytes` fields are **base64** strings (`tracking_id` is `"trackingId":"AQID"`);
- enums are their **names** (`"event":"EVENT_TYPE_BILLING"`), not numbers;
- an unknown field is an error (`400`), so a typo never reaches the cloud silently.

The `.proto` files in `base/v1/` are the reference for every field.

Optional header `X-QA-Run-Id: <text>`: the gateway writes it to its log next to
each call. Use the id of your test run, so the log can be matched to the test.

---

## Answers and HTTP status

A call the cloud answered returns HTTP `200` with the cloud's code in the body,
whatever the code is. Only the cases below use another status.

```json
{
  "code": "OK",
  "response": { "trackingId": "AQID" }
}
```

| Field | Meaning |
|---|---|
| `code` | The `RPCServerResponseCode` name: `OK`, `UNAUTHORIZED`, `OUTDATED`, `INVALID_REQUEST`, `FORBIDDEN`, and so on. |
| `response` | The protobuf response in protojson. Omitted when the method has none, or when the cloud sent none. |
| `error` | The SDK's error text, when the SDK returned one. Omitted otherwise. |

| HTTP | When | Body |
|---|---|---|
| `200` | The cloud answered. The code can still be a refusal, e.g. `OUTDATED` or `UNAUTHORIZED`. | `code`, `response`, `error` |
| `400` | The body is not a valid request (bad JSON, unknown field, wrong type). Nothing was sent. | `{"error":"invalid_json","message":"..."}` |
| `401` | Missing or wrong bearer token. | `{"error":"unauthorized","message":"..."}` |
| `413` | Body larger than 1 MiB. | `{"error":"body","message":"..."}` |
| `502` | No answer from the cloud: `NETWORK_ERROR` or `UNKNOWN`. | `code`, `error` |

Two codes matter for test scenarios:

- **`OUTDATED`** means the Target context of the `tracking_id` has expired. The
  context lives 15 minutes by default. A Report later than that is answered
  `OUTDATED`, is not billed, and must not be retried. The gateway passes it on
  unchanged.
- **`NETWORK_ERROR`** means the request never got an answer: no connection, a
  refused handshake, a timeout. It is the gateway's and the network's problem,
  not the cloud's verdict.

---

## Calling it

Set the variables once:

```bash
export QA=http://127.0.0.1:8080
export TOKEN="$QA_GATEWAY_TOKEN"
```

Check that the gateway runs and which environment it talks to:

```bash
curl -s $QA/healthz
```

A Target for one device id (the `id` is the base64 of the identifier bytes):

```bash
curl -s -X POST $QA/v1/target \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -H "X-QA-Run-Id: run-2026-12-14-001" \
  -d '{
        "uids": [{"id": "AQID", "type": "DEVICE_ID"}],
        "match": [{"placement": 1, "trafficType": "TRAFFIC_TYPE_DISPLAY_SENSITIVE"}]
      }'
```

The names of `match` fields and enums are in `base/v1/match.proto` and
`base/v1/common.proto`. Use the names of your own test data.

A Report on the tracking id from the Target above (`tracking_id` must be the
base64 value from the `response.trackingId` of that Target):

```bash
curl -s -X POST $QA/v1/report \
  -H "Authorization: Bearer $TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
        "trackingId": "AQID",
        "event": "EVENT_TYPE_BILLING",
        "rules": [{"placement": 1, "eventsCount": 1, "spa": "<spa-id>"}]
      }'
```

Every rule needs exactly one payer: `spa` (preferred) or `pi`.

### Python

```python
import os
import requests

QA = "http://127.0.0.1:8080"
HEADERS = {
    "Authorization": f"Bearer {os.environ['QA_GATEWAY_TOKEN']}",
    "X-QA-Run-Id": "run-2026-12-14-001",
}

resp = requests.post(
    f"{QA}/v1/target",
    headers=HEADERS,
    json={"uids": [{"id": "AQID", "type": "DEVICE_ID"}]},
    timeout=10,
)
body = resp.json()
assert body["code"] == "OK", body
tracking_id = body["response"]["trackingId"]  # base64 string
```

### C#

```csharp
using System.Net.Http;
using System.Net.Http.Headers;
using System.Text;
using System.Text.Json;

var http = new HttpClient { BaseAddress = new Uri("http://127.0.0.1:8080") };
http.DefaultRequestHeaders.Authorization =
    new AuthenticationHeaderValue("Bearer", Environment.GetEnvironmentVariable("QA_GATEWAY_TOKEN"));
http.DefaultRequestHeaders.Add("X-QA-Run-Id", "run-2026-12-14-001");

var body = """{"uids":[{"id":"AQID","type":"DEVICE_ID"}]}""";
var resp = await http.PostAsync("/v1/target",
    new StringContent(body, Encoding.UTF8, "application/json"));
using var doc = JsonDocument.Parse(await resp.Content.ReadAsStringAsync());
var code = doc.RootElement.GetProperty("code").GetString(); // "OK", "OUTDATED", ...
```

Generated clients from an OpenAPI description are not part of this version of
the gateway. Until there is one, write the models by hand from `base/v1/*.proto`.

---

## Environments

One gateway serves one cloud. To test two environments, run two gateways, each
with its own certificate, port and token:

```bash
QA_GATEWAY_TOKEN=... bin/qa-gateway -profile stage -addr <stage-host>:7937 \
  -serverName <stage-host> -cert ./certs/stage.pem -key ./certs/stage-key.pem \
  -listen 127.0.0.1:8081

QA_GATEWAY_TOKEN=... bin/qa-gateway -profile prod -addr cloud.mygaru.com:7937 \
  -cert ./certs/prod.pem -key ./certs/prod-key.pem \
  -listen 127.0.0.1:8080
```

The target cloud is fixed at start on purpose. A request cannot send the
certificate to another host, so the test code cannot point the gateway at an
address it was not started with.

`-serverName` must match the name on the cloud's certificate. If the cloud
serves its certificate under the host you dial, the default (the host of
`-addr`) is enough.

---

## Certificates

The gateway loads `-cert` and `-key` at start.

The SDK renews a certificate on its own, a week before it expires. The gateway
saves the renewed pair over `-cert` and `-key`, so a restart keeps it. If the
files are not writable, the renewal fails, the log says so, and the old
certificate stays in use until it expires.

Keep the key file readable only by the user who runs the gateway.

---

## Tests

The gateway's own tests use a fake cloud and do not need network access:

```bash
go test ./cmd/qa-gateway/ -v
```

They check the token, the status codes, the protojson mapping, the body limit,
and that invalid bodies never reach the cloud.

---

## Troubleshooting

| Symptom | Likely cause |
|---|---|
| `client certificate refused before dialing` | The certificate is not valid for the cloud. Pass the issuing CA with `-clientCA`. |
| `401 unauthorized` | The `Authorization` header is missing, or the token differs from `QA_GATEWAY_TOKEN`. |
| `400 invalid_json` with `unknown field` | A field name is wrong. Check `base/v1/*.proto`; names are lowerCamelCase. |
| `502` with `NETWORK_ERROR` | The cloud did not answer: check `-addr`, the network, and that `-timeout` is long enough. |
| `200` with `UNAUTHORIZED` or `FORBIDDEN` | The cloud answered and refused: the certificate or the identity behind it is not allowed this call. |
| `200` with `OUTDATED` on a Report | The Target was more than 15 minutes earlier. Make a new Target, then the Report. |
| `200` with `INVALID_REQUEST` on a Report | A rule has no payer, has both, or its `pi` is not a UUID. |
| `WARNING: ... is not a loopback address` | `-listen` is reachable from other hosts. Use `127.0.0.1` unless you need more. |

---

## Layout

```text
cmd/qa-gateway/
├── main.go          flags, certificate, server start and shutdown
├── handler.go       the RPC routes, the token check, the JSON envelope
├── handler_test.go  tests with a fake cloud
└── README.md        this file
```
