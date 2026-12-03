# Authentication flows

## 1. Data request from an end user

```mermaid
sequenceDiagram
    participant U as User
    participant G as api-gateway
    participant P as policy-enforcer
    participant O as orchestrator
    participant A as agent (UVA)
    U->>G: POST /api/v1/requestApproval<br/>Authorization: Bearer <user token>
    G->>G: verify token (AUTH_*), user = token subject
    G->>P: requestApproval (RabbitMQ, user_id=api-gateway)
    P->>O: validationResponse (RabbitMQ, user_id=policy-enforcer)
    O->>O: mint one job token per agent (TOKEN_ISSUER_*)
    O->>A: compositionRequest (RabbitMQ, user_id=orchestrator)
    O->>G: requestApprovalResponse + provider_tokens (RabbitMQ)
    G->>A: POST /agent/v1/sqlDataRequest/uva<br/>Authorization: Bearer <job token for UVA>
    A->>A: verify token, check job and user
    A-->>G: result
    G-->>U: result
```

Steps:

1. The user sends the request with a bearer token. api-gateway verifies the token with its `AUTH_*` providers (for example `oidc`).
2. api-gateway takes the user from the token subject. It ignores the user name in the request body. The token subject must be the user name in the etcd agreements, because policy-enforcer matches on it.
3. policy-enforcer checks the agreements. The orchestrator makes the job.
4. The orchestrator mints one job token for each agent of the job (`go/cmd/orchestrator/job_tokens.go`):

   | Claim | Value |
   |-------|-------|
   | `iss` | `dynamos-orchestrator` |
   | `aud` | the agent (for example `UVA`) |
   | `sub` | the user |
   | `scope` | `agent:<requestType>` (for example `agent:sqlDataRequest`) |
   | `attrs.jobId` | the job ID |
   | `exp` | 5 minutes after issue |

   The tokens go to api-gateway in the field `provider_tokens` of `RequestApprovalResponse`.
5. api-gateway sends each agent its own token.
6. The agent verifies the token (signature, issuer, audience = its `DATA_STEWARD_NAME`, scope). Then it checks that the token subject is the user of the request and that `attrs.jobId` is the job of the request (`authorizeJob` in `go/cmd/agent/token_validation.go`). A token for one job or one agent does not work for another.

## 2. Data request from a DSP participant

```mermaid
sequenceDiagram
    participant C as DSP consumer
    participant D as dsp-connector
    participant T as transfer-process-service
    participant G as api-gateway
    C->>D: Transfer Request<br/>Authorization: <DAT>
    D->>D: check DAT claims (exp, lifetime, aud = this connector)
    D->>D: verify DAT (DID signature), participant = DID
    D->>D: agreement is FINALIZED and owned by the participant
    D->>D: mint service token (TOKEN_ISSUER_*)
    D->>T: create transfer (internal API)<br/>Authorization: Bearer <service token>
    T->>T: verify service token (AUTH_*)
    T->>T: check agreement again (etcd): FINALIZED, same steward, same participant
    T->>T: mint participant token (TOKEN_ISSUER_*)
    T->>G: POST /api/v1/requestApproval<br/>Authorization: Bearer <participant token>
    Note over G: then the same steps as flow 1
```

Every DSP handler of dsp-connector runs behind `auth.Middleware` with the `dat` provider (`go/pkg/auth/dat`, wired in `go/cmd/dsp-connector/dsp_auth.go`). The middleware puts the participant `Principal` in the request context, and the handler reads the participant DID from it. Only `/health` and the version endpoints are open. dsp-connector also accepts a DAT sent without the `Bearer` scheme, because DSP clients can send the token itself.

The `dat` provider accepts a DAT only when all of these are true (`go/pkg/auth/dat/claims.go`):

- It has `exp`, and it is not expired (30 seconds of clock leeway).
- It is not valid for longer than `DAT_MAX_LIFETIME` (default `1h`), from now and from `iat`.
- Its `aud` contains one of the DIDs in `DAT_AUDIENCE`, the DIDs of this connector. When `DAT_AUDIENCE` is empty, every DAT is refused.
- Its signature matches the key in the DID document of its `iss`.

The claim checks come first, so a token that breaks a rule does not cause a DID document fetch.

The DID document fetch (`go/pkg/auth/dat/didweb.go`) is limited:

- dsp-connector fetches only from hosts in `DID_WEB_ALLOWED_HOSTS`. An entry is the decoded did:web host segment (`host` or `host:port`), or `*.example.com` for every subdomain on the default port. When the list is empty, every DAT is refused and nothing is fetched.
- One fetch has a total timeout of `DID_WEB_TIMEOUT` (default `5s`), with shorter dial and TLS timeouts. dsp-connector does not follow redirects and reads at most 64 KiB.
- The `id` of the document must be the DID.

| DID document fetch | Answer of the DSP endpoint |
|--------------------|----------------------------|
| Host not allowed, `404` or another `4xx`, a redirect, a bad or too large document | `401` `missing-authorization` |
| Host not reachable, timeout, `5xx` or `429` | `503` `identity-unavailable`. The token can be valid, so the participant can try again. |

The `dat` auth provider gives `auth.ErrUnavailable` for the second row.

dsp-connector mints a new service token for each call to the internal API of catalog-service, transfer-process-service or negotiation-service (`go/cmd/dsp-connector/internal_auth.go`). Each service gets its own audience and scope, so a token for one service does not work at another:

| Claim | catalog-service | transfer-process-service | negotiation-service |
|-------|-----------------|--------------------------|---------------------|
| `iss` | `dynamos-dsp-connector` | `dynamos-dsp-connector` | `dynamos-dsp-connector` |
| `aud` | `catalog-service` (`CATALOG_SERVICE_AUDIENCE`) | `transfer-process-service` (`TRANSFER_SERVICE_AUDIENCE`) | `negotiation-service` (`NEGOTIATION_SERVICE_AUDIENCE`) |
| `sub` | `dsp-connector` | `dsp-connector` | `dsp-connector` |
| `kind` | `service` | `service` | `service` |
| `scope` | `catalog-service:internal` | `transfer-process-service:internal` | `negotiation-service:internal` |
| `exp` | 1 minute after issue | 1 minute after issue | 1 minute after issue |

The internal APIs use one rule (`go/pkg/auth/internalapi`). `/health` does not need a token. Every other path needs a valid token with the scope of the service and an allowed kind. The service answers 401 without a valid token and 403 for a token of another kind or without the scope.

| Service | Allowed kinds | Callers |
|---------|---------------|---------|
| catalog-service | `service` | dsp-connector |
| transfer-process-service | `service` | dsp-connector |
| negotiation-service | `service`, `user` | dsp-connector, operators |

A `participant` token never reaches an internal API, because these APIs trust their caller for the participant of a catalog request, a transfer or a negotiation.

transfer-process-service mints this token (`go/cmd/transfer-process-service/gateway_auth.go`):

| Claim | Value |
|-------|-------|
| `iss` | `dynamos-transfer-process-service` |
| `aud` | `api-gateway` (`GATEWAY_TOKEN_AUDIENCE` changes it) |
| `sub` | the participant DID |
| `kind` | `participant` |
| `scope` | `gateway:requestApproval` |
| `exp` | 2 minutes after issue |

api-gateway accepts a token of kind `service` or `participant` only when it has the scope `gateway:requestApproval`. A `participant` token must also have a DID as its subject (`did:<method>:<id>`, `api.ValidParticipantDID`). The agreements of end users are keyed by their user names, so a participant token with a user name as subject would act for that user. transfer-process-service does not mint a participant token for a participant that is not a DID.

### Network layer (Linkerd)

The charts of catalog-service, negotiation-service and transfer-process-service also add a Linkerd authorization policy (`templates/meshpolicy.yaml`). It is a second layer under the service tokens:

- A `Server` covers port 8080 of every pod in the namespace. Its default is `deny`.
- An `AuthorizationPolicy` with a `MeshTLSAuthentication` allows only the mesh identity of dsp-connector (ServiceAccount `default` in the namespace `dsp-connector`).
- The Linkerd proxy refuses every other caller with `403`, also a caller outside the mesh, before the request gets to the service. A caller with a valid token from another pod also gets `403`.
- `kubectl port-forward` does not go through the proxy, so the policy does not apply to it. Operators use a port-forward and a token to call negotiation-service.

### Operators on negotiation-service

On the Provider side, negotiation-service does not send the offer, the agreement or the `FINALIZED` event by itself. An operator sends them to the internal API (`/internal/v1/negotiations/{id}/offer`, `/agreement`, `/events`). `FINALIZED` also gives the participant access to data (the policy-enforcer relation), so these are admin actions.

- In Tilt, use `$DYNAMOS_OPERATOR_TOKEN`. The negotiation-service chart accepts it (`static-dev`, scope `negotiation-service:internal`).
- In production, add an identity provider to `AUTH_PROVIDERS` of negotiation-service (for example `oidc`), whose operator tokens have the scope `negotiation-service:internal`.
- The DSP TCK workflow gives its auto-responders (which play the operator) a token signed with the key of the run.

### Consumer role (DYNAMOS starts a negotiation or a transfer)

`POST /api/v1/negotiations/initiate` and `POST /api/v1/transfers/initiate` on dsp-connector are not DSP messages. They make DYNAMOS start a negotiation or a transfer with a remote Provider, under its own identity.

- The caller sends a DAT. dsp-connector verifies it, and the DID must be in `CONSUMER_INITIATORS`. When the list is empty (the default), both endpoints answer `403` to every caller.
- `/transfers/initiate` also requires that the caller started the negotiation.
- DYNAMOS stores the verified DID, never the caller's token. The outbound messages carry DYNAMOS's own credential: an STS token, else `PARTY_DAT`.

## 3. Orchestrator API (operators and tools)

The orchestrator API (`/api/v1/...`) needs a token from the `AUTH_*` providers of the orchestrator:

| Request | Scope |
|---------|-------|
| `GET`, `HEAD` | `orchestrator:read` (or `orchestrator:write`) |
| `PUT`, `POST` and other methods | `orchestrator:write` |
| `/updateEtc` (any method) | `orchestrator:write` |

`ORCHESTRATOR_READ_SCOPE` and `ORCHESTRATOR_WRITE_SCOPE` change the scope names, for example to Entra app role values. The orchestrator answers 401 without a valid token and 403 without the scope.

## 4. RabbitMQ messages

Each sidecar connects with its own RabbitMQ user and sets the AMQP `user_id` of each message to that user. RabbitMQ refuses a message with a different `user_id`. The receiving sidecar drops a message when its sender may not send that type (`go/cmd/sidecar/sender_auth.go`):

| Message type | Allowed senders |
|--------------|-----------------|
| `requestApproval` | `api-gateway` |
| `validationResponse` | `policy-enforcer` |
| `policyUpdate` | `policy-enforcer`, `orchestrator` |
| `compositionRequest` | `orchestrator` |
| `requestApprovalResponse` | `orchestrator` |
| `sqlDataRequest` | `agent-*` |
| `microserviceCommunication` | `agent-*`, `job-*` |

A message without `user_id` is dropped. The broker permissions also limit which queues each user can read and which routing keys it can publish to. See [Operations](./Operations.md#rabbitmq-users).

## 5. Browser access (CORS)

orchestrator, api-gateway and the agents send CORS headers only for the origins in `CORS_ALLOWED_ORIGINS`. When the variable is empty, they send no CORS headers, and browsers block calls from other origins. Server-to-server callers do not use CORS.
