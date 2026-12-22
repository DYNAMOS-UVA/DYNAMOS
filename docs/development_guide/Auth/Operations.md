# Auth operations

## Keys, passwords and Secrets

`scripts/auth-secrets.sh` makes all auth material and puts it in Kubernetes Secrets. `./dynamos-dev.sh up` and `configuration/dynamos-configuration.sh` run it. You can run it again at any time: it adds only what is missing and does not replace a key or a password.

The files are in `.dev/auth` (git ignores this directory). `AUTH_KEYS_DIR` changes the directory.

| File | Use |
|------|-----|
| `orchestrator.key.pem`, `orchestrator.pub.pem` | The orchestrator signs job tokens. The agents verify them. |
| `transfer-process-service.key.pem`, `.pub.pem` | transfer-process-service signs participant tokens. api-gateway verifies them. |
| `dsp-connector.key.pem`, `.pub.pem` | dsp-connector signs service tokens for the internal APIs. catalog-service, transfer-process-service and negotiation-service verify them. |
| `dev-user-token`, `dev-operator-token` | Tokens for the `static-dev` provider (Tilt only). |
| `rabbitmq/<user>.password` | One RabbitMQ password for each user. |
| `rabbitmq/erlang.cookie` | The Erlang cookie of RabbitMQ. It gives full control of the broker. |

The Secret `dynamos-auth` (mounted at `/etc/dynamos/auth`):

| Namespace | Keys |
|-----------|------|
| `orchestrator` | `orchestrator.key.pem`, `dev-operator-token` |
| `uva`, `vu`, `surf` | `orchestrator.pub.pem` |
| `transfer-process-service` | `transfer-process-service.key.pem`, `dsp-connector.pub.pem` |
| `api-gateway` | `transfer-process-service.pub.pem`, `dev-user-token` |
| `dsp-connector` | `dsp-connector.key.pem` |
| `negotiation-service` | `dsp-connector.pub.pem`, `dev-operator-token` |
| `catalog-service` | `dsp-connector.pub.pem` |

The Secret `dynamos-rabbitmq` (the sidecars read their password as `AMQ_PASSWORD`, the RabbitMQ pod reads the cookie):

| Namespace | Keys |
|-----------|------|
| `core` | `erlang-cookie` |
| `orchestrator` | `orchestrator`, `policy-enforcer` |
| `api-gateway` | `api-gateway` |
| `uva`, `vu`, `surf` | `agent-<s>`, `job-<s>` |

Commands:

| Command | What it does |
|---------|--------------|
| `scripts/auth-secrets.sh` | Makes missing keys and passwords, applies the Secrets and the RabbitMQ users. |
| `scripts/auth-secrets.sh secrets` | Makes missing keys and passwords and applies the Secrets. It does not need RabbitMQ. Run it before you install the core chart. |
| `scripts/auth-secrets.sh status` | Shows each key, password and open rotation. |
| `scripts/auth-secrets.sh --print` | Shows the dev tokens and the RabbitMQ admin password as shell exports. `./dynamos-dev.sh tokens` does the same. |
| `scripts/auth-secrets.sh rotate NAME` | Replaces a key (see below). |
| `scripts/auth-secrets.sh retire NAME` | Removes the old key after a rotation. |

## Dev tokens

Only the Tilt images accept the dev tokens (`-tags authdev`). The production images do not start with the `static-dev` provider.

| Token | Service | Identity |
|-------|---------|----------|
| `DYNAMOS_USER_TOKEN` | api-gateway | user `jorrit.stutterheim@cloudnation.nl` |
| `DYNAMOS_OPERATOR_TOKEN` | orchestrator, negotiation-service | service `dynamos-operator`, scopes `orchestrator:read`, `orchestrator:write` (orchestrator) and `negotiation-service:internal` (negotiation-service) |

`scripts/test_system_behavior.py` reads both variables. `go/cmd/loadtest` reads the orchestrator token from `DYNAMOS_TOKEN`.

## Mint a token by hand

`go/cmd/authtool` makes keys and tokens for the `jwt` provider. Use it for debugging and operations only.

```bash
cd go
# Key pair (same format as: openssl genpkey -algorithm ed25519)
go run ./cmd/authtool keygen -name my-service -out ./keys

# Job token for agent UVA
go run ./cmd/authtool token -key ../.dev/auth/orchestrator.key.pem \
  -issuer dynamos-orchestrator -sub jorrit.stutterheim@cloudnation.nl \
  -aud UVA -scope agent:sqlDataRequest -attr jobId=<job id> -ttl 5m
```

## Key rotation

The verifiers accept a token from any key in their public key file. A rotation uses this overlap, so tokens stay valid during the change:

1. Run `scripts/auth-secrets.sh rotate orchestrator`. The script:
   1. makes the next key;
   2. lets the verifiers trust the current and the next key, then restarts the verifiers and waits;
   3. lets the issuer sign with the next key, then restarts the issuer and waits.
2. Wait for the grace period (default 600 seconds, `AUTH_ROTATION_GRACE`). Tokens from the old key expire in this time.
3. Run `scripts/auth-secrets.sh retire orchestrator`. The verifiers stop trusting the old key. The command refuses to run before the grace period ends. `--force` skips the wait.

If `rotate` stops before it is complete, run it again. It continues from the step where it stopped.

| Key | Verifiers | Issuer |
|-----|-----------|--------|
| `orchestrator` | `uva`, `vu`, `surf` | `orchestrator` |
| `transfer-process-service` | `api-gateway` | the three transfer-process-service deployments |
| `dsp-connector` | the three catalog-service, the three transfer-process-service and the three negotiation-service deployments | the three dsp-connector deployments |

Dev tokens and RabbitMQ passwords have no overlap:

- `rotate dev-user-token` (or `dev-operator-token`) replaces the token and restarts the service that accepts it.
- `rotate rabbitmq` replaces all RabbitMQ passwords and restarts all services with a sidecar. Open connections stay up. Running jobs keep their connection; new jobs use the new password.

### Rotate the RabbitMQ Erlang cookie

RabbitMQ reads the cookie only when it starts. The rotation restarts the broker and closes all connections, so do it when no jobs run.

1. Run `scripts/auth-secrets.sh rotate rabbitmq-cookie`. The script:
   1. makes a new cookie and updates the Secret;
   2. restarts RabbitMQ and waits;
   3. restarts all services with a sidecar and waits.
2. Wait about 30 seconds. The old service pods still take messages while they stop, so a request can get `408` in this time.
3. Start the jobs again that stopped.

The queues and the users stay. If the command stops before it is complete, run it again. It then makes another new cookie.

## Run the DSP services without Kubernetes

catalog-service, transfer-process-service and negotiation-service do not start without `AUTH_PROVIDERS`, and dsp-connector does not start without `TOKEN_ISSUER_PROVIDER`. This is also true for `go run -tags local`. To run them on your computer (for example for the DSP TCK), make a key pair and give each service its half:

```bash
cd go
go run ./cmd/authtool keygen -name dsp-connector -out ../.dev/auth-local

AUTH_PROVIDERS=jwt \
AUTH_JWT_ISSUER=dynamos-dsp-connector \
AUTH_JWT_AUDIENCE=catalog-service \
AUTH_JWT_PUBLIC_KEY_FILES=../.dev/auth-local/dsp-connector.pub.pem \
DATA_STEWARD_NAME=VU go run -tags local ./cmd/catalog-service

AUTH_PROVIDERS=jwt \
AUTH_JWT_ISSUER=dynamos-dsp-connector \
AUTH_JWT_AUDIENCE=transfer-process-service \
AUTH_JWT_PUBLIC_KEY_FILES=../.dev/auth-local/dsp-connector.pub.pem \
DATA_STEWARD_NAME=VU go run -tags local ./cmd/transfer-process-service

AUTH_PROVIDERS=jwt \
AUTH_JWT_ISSUER=dynamos-dsp-connector \
AUTH_JWT_AUDIENCE=negotiation-service \
AUTH_JWT_PUBLIC_KEY_FILES=../.dev/auth-local/dsp-connector.pub.pem \
DATA_STEWARD_NAME=VU go run -tags local ./cmd/negotiation-service

TOKEN_ISSUER_PROVIDER=jwt \
TOKEN_ISSUER_JWT_ISSUER=dynamos-dsp-connector \
TOKEN_ISSUER_JWT_PRIVATE_KEY_FILE=../.dev/auth-local/dsp-connector.key.pem \
DAT_AUDIENCE='did:web:localhost%3A8090' \
DID_WEB_ALLOWED_HOSTS=localhost:9999 \
DATA_STEWARD_NAME=VU go run -tags local ./cmd/dsp-connector
```

To call the negotiation-service internal API by hand (as the operator, or for the TCK auto-responders in `NEGOTIATION_SERVICE_TOKEN`), mint a token with the local key:

```bash
go run ./cmd/authtool token -key ../.dev/auth-local/dsp-connector.key.pem \
  -issuer dynamos-dsp-connector -sub my-operator -kind service \
  -aud negotiation-service -scope negotiation-service:internal -ttl 30m
```

Use this only with a local key. Do not sign operator tokens with the cluster key of dsp-connector.

The DSP TCK workflow (`.github/workflows/dsp-tck.yml`) does the same with a key pair that it makes for each run.

## RabbitMQ users

Each sidecar has its own RabbitMQ user (`scripts/auth-rabbitmq.sh`):

| User | Sidecar of | Can read | Can publish to |
|------|------------|----------|----------------|
| `orchestrator` | orchestrator | `orchestrator-in` | `policyEnforcer-in`, `api-gateway-in`, `<STEWARD>-in` |
| `policy-enforcer` | policy-enforcer | `policyEnforcer-in` | `orchestrator-in` |
| `api-gateway` | api-gateway | `api-gateway-in` | `policyEnforcer-in` |
| `agent-<s>` | agent `<S>` | `<S>-in`, its job queues | `<STEWARD>-in` (third party), its job queues |
| `job-<s>` | jobs of agent `<S>` | its job queues | `<S>-in` |
| `dynamos-admin` | (management UI) | all | all |

`<s>` is the steward in lower case, `<S>` in upper case. A job queue name ends with the steward and a counter (for example `jorrit-stutterheim-1a2b3c4duva1`). The permissions depend on this name format.

The script also:

- removes the old users `normal_user` and `guest`;
- writes the broker state to the definitions file on the RabbitMQ volume (`/mnt/definitions.json`), so a restart does not add the old users again.

RabbitMQ has no default user. Until the script creates the users, nobody can log in.

## RabbitMQ access

The Service `rabbitmq` in `core` is `ClusterIP`. It has no node ports. To open the management UI:

1. Run `kubectl port-forward -n core svc/rabbitmq 15672:15672`. Keep this command running.
2. Run `./dynamos-dev.sh tokens` to show `DYNAMOS_RABBITMQ_ADMIN_PASSWORD`.
3. Open http://localhost:15672/ and log in as `dynamos-admin`.

A sidecar that you build with `-tags local` connects to `localhost:30020`. Run `kubectl port-forward -n core svc/rabbitmq 30020:5672` first.

Prometheus gets the metrics in the cluster, on port 15692.

## Upgrade a cluster that has the old cookie

Older versions used a fixed Erlang cookie and node ports. The cookie is in the public git history, so replace it. `./dynamos-dev.sh up` does not upgrade the core chart of a cluster that exists.

**Caution:** do not use `configuration/dynamos-configuration.sh` for this upgrade. It replaces the saved RabbitMQ definitions, and the broker loses its queues.

Do these steps when no jobs run. The new broker gets the users and the queues, but not the messages in the queues.

1. Select the cluster: `kubectl config use-context kind-dynamos`.
2. Run `scripts/auth-secrets.sh`. The script makes the new cookie and saves the users and the queues of the broker.
3. Upgrade the chart. This restarts RabbitMQ with the new cookie:
   ```bash
   helm upgrade -f charts/core/values.yaml core charts/core --set hostPath="$PWD"
   ```
4. Run `scripts/auth-secrets.sh` again. The script waits for the broker and checks the users.
5. Make sure that all pods are ready: `kubectl get pods -A`. The services lose their connection to RabbitMQ, restart some times, and then connect again. You do not have to restart them.

You can also delete the local cluster and make a new one with `./dynamos-dev.sh reset` and `./dynamos-dev.sh up`. This deletes all data in the cluster.

## Troubleshooting

| Problem | Cause and solution |
|---------|--------------------|
| A service stops at startup with `Failed to configure ... authentication` | The auth settings are missing or wrong. Read the error. For the orchestrator in production, set `AUTH_PROVIDERS`. |
| `staticdev: provider is disabled in this build` | The image was built without `-tags authdev`. Use the Tilt image, or remove `static-dev` from the configuration. |
| A pod stays in `ContainerCreating` with `secret "dynamos-auth" not found` | Run `scripts/auth-secrets.sh` (or `./dynamos-dev.sh up`). |
| `401` from api-gateway or the orchestrator | The token is missing, expired, from another issuer, or for another audience. The service log has the reason (never the token). |
| dsp-connector: `transfer-process-service returned 401` | transfer-process-service does not trust the key of dsp-connector. Run `scripts/auth-secrets.sh`, then restart the transfer-process-service pods. |
| dsp-connector: `catalog-service returned 401` | catalog-service does not trust the key of dsp-connector. Run `scripts/auth-secrets.sh`, then restart the catalog-service pods. |
| `403` from catalog-service | The token is not a service token, or it does not have the scope `catalog-service:internal`. Only dsp-connector can call the internal API. |
| `403` from transfer-process-service | The token is not a service token, or it does not have the scope `transfer-process-service:internal`. Only dsp-connector can call the internal API. |
| `401` or `403` from negotiation-service | The token is missing, from another issuer, for another audience, a `participant` token, or without the scope `negotiation-service:internal`. In Tilt, operators use `$DYNAMOS_OPERATOR_TOKEN`. |
| `403` from catalog-service, negotiation-service or transfer-process-service, and the service log has no `internal API request rejected` line | The Linkerd proxy refused the caller: its mesh identity is not in `meshPolicy.allowedClients`. Only dsp-connector can call these services in the cluster. Use `kubectl port-forward` for manual calls. |
| `401` from a DSP endpoint of dsp-connector for every participant | `DAT_AUDIENCE` is empty (dsp-connector logs this at startup). Set `datAudience.<party>` to the DID of this connector. |
| `401` from a DSP endpoint for one participant, and the dsp-connector log has `token is not for this connector`, `missing exp claim`, `token is expired` or `valid for longer than` | The DAT of the participant breaks a claim rule. The participant must ask its STS for a token with `aud` = the DID of this connector and a short lifetime. A static `PARTY_DAT` from another DYNAMOS must follow the same rules. |
| `403` from api-gateway, and its log has `participant token subject is not a DID` | A participant token names a user name, not a DID. Only DSP participants (DIDs) get participant tokens. End users need a `user` token from the identity provider. |
| transfer-process-service: `transfer participant is not a DID` | The transfer record holds a participant that is not a DID, so no job starts. A DSP transfer always has the verified DID of the participant. |
| `401` from a DSP endpoint, and the dsp-connector log has `not in DID_WEB_ALLOWED_HOSTS` | The DID host of the participant is not allowed. Add it to `didWebAllowedHosts`. An empty list refuses every DAT (dsp-connector logs this at startup). |
| `503` `identity-unavailable` from a DSP endpoint | dsp-connector could not fetch the DID document of the participant: the host is down, too slow (`DID_WEB_TIMEOUT`), or answers `5xx` or `429`. The log has `DID document unavailable` and the reason. |
| `403 forbidden` from `/negotiations/initiate` or `/transfers/initiate` | The DID of the caller is not in `CONSUMER_INITIATORS` of dsp-connector (Helm value `consumerInitiators`). The default list is empty. |
| A remote Provider refuses a Consumer-role message from DYNAMOS (`401`) | negotiation-service or transfer-process-service has no own credential. Set `PARTY_DAT` (or the `STS_*` settings) on both services. DYNAMOS no longer forwards the initiate caller's DAT. |
| `403` from the orchestrator | The token has no `orchestrator:write` scope (or no `orchestrator:read` scope for a read). |
| `403` from an agent | The job token is for another job or user. |
| The RabbitMQ pod stays in `ContainerCreating` with `secret "dynamos-rabbitmq" not found` | The Erlang cookie is missing. Run `scripts/auth-secrets.sh secrets`. |
| Sidecar: `Exception (403) Reason: "username or password not allowed"` | The pod has an old RabbitMQ password or user. Run `scripts/auth-secrets.sh`, then restart the pod. |
| Sidecar: `Dropped RabbitMQ message` | The sender may not send this message type, or the message has no `user_id`. Check that all sidecars run the same image. |
| Sidecar: `Message to <queue> failed: broker refused the message` | The user may not publish to that routing key. Check the queue name against the table above. |
| Job pods do not get messages | The job queue name does not end with the steward and a counter, so the `job-<s>` user can not read it. |
