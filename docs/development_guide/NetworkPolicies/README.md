# Network policies

DYNAMOS uses Kubernetes NetworkPolicies to control the traffic between its pods. Each DYNAMOS namespace denies all ingress and egress traffic. Allow rules then open only the flows that the services need.

The data stewards (`uva`, `vu`, `surf`) have their own namespaces. The policies do not let a pod in one agent namespace connect to a pod in another agent namespace.

The policies are a layer under the other controls. They do not replace the [authentication](../Auth/README.md) of the APIs, the RabbitMQ users or the Linkerd authorization of the DSP services (`templates/meshpolicy.yaml`).

## Contents

- [How it works](#how-it-works)
- [Traffic matrix](#traffic-matrix)
- [Values](#values)
- [Flows that depend on the installation](#flows-that-depend-on-the-installation)
- [Add a policy for a new service](#add-a-policy-for-a-new-service)
- [Debug a blocked flow](#debug-a-blocked-flow)
- [Limits](#limits)
- [Local cluster](#local-cluster)

## How it works

Each chart makes the policies for the namespaces of its workloads:

| Chart | Namespaces | Template |
|-------|------------|----------|
| `namespaces` | `ingress` (the NGINX ingress controller is a third-party chart) | `templates/networkpolicy.yaml` |
| `core` | `core` | `templates/networkpolicy.yaml` |
| `orchestrator` | `orchestrator` | `templates/networkpolicy.yaml` |
| `api-gateway` | `api-gateway` | `templates/networkpolicy.yaml` |
| `agents` | `uva`, `vu` | `templates/networkpolicy.yaml` |
| `thirdparty` | `surf` | `templates/networkpolicy.yaml` |
| `catalog-service`, `negotiation-service`, `transfer-process-service`, `dsp-connector` | the namespace with the same name | `templates/networkpolicy.yaml` |

In each namespace, the chart makes these policies:

1. `default-deny`: selects all pods and denies all ingress and egress traffic.
2. `base-egress`: lets all pods use DNS, the Linkerd control plane and the trace collector.
3. One policy for each workload. It has the name of the workload and allows only the flows of the [traffic matrix](#traffic-matrix).

NetworkPolicies are additive. A connection is allowed when one policy of the source pod allows the egress, and one policy of the destination pod allows the ingress.

The helpers are in `templates/_networkpolicy.tpl`. The same file is in all ten charts. If you change it, change all copies.

### Selectors

- A namespace is selected with the label `kubernetes.io/metadata.name`. Kubernetes sets this label on each namespace.
- A pod is selected with a stable label of its workload:
  - `app: <name>` for the orchestrator, the policy enforcer, api-gateway, the agents and the `core` workloads.
  - `jobOf: <steward>` for the job pods. `go/cmd/agent/deploy_job.go` sets this label.
  - `app.kubernetes.io/name: <service>` for the DSP services. This label is the same for the `uva`, `vu` and `surf` instances of a service.
- All policies have the labels `app.kubernetes.io/part-of: dynamos` and `app.kubernetes.io/component: network-policy`.

### Linkerd

Most DYNAMOS pods are meshed. When a meshed pod connects to another meshed pod, the Linkerd proxy of the client connects to port **4143** of the server. This is the inbound port of the proxy, not the port of the application. Thus the rules to a meshed server allow the application port and port 4143.

A client that is not meshed connects to the application port. Examples are the NGINX ingress controller, Prometheus and the job pods.

## Traffic matrix

"Mesh" means that the rule also allows port 4143. All ports are TCP, except DNS.

### All DYNAMOS namespaces (`base-egress`)

| Source | Destination | Ports | Reason |
|--------|-------------|-------|--------|
| All pods | `kube-system`, `k8s-app: kube-dns` | 53 UDP and TCP | DNS |
| All pods | `linkerd`, identity and destination | 8080, 8086, 8090 | Linkerd proxy: certificates, service discovery, policy |
| All pods | `linkerd-jaeger`, `component: collector` | 55678, 4317, mesh | Traces (`OC_AGENT_HOST`, Python tracer, Linkerd proxy) |

### Services

| Source | Destination | Ports | Reason (code) |
|--------|-------------|-------|---------------|
| Any source | `ingress`, NGINX | 80, 443 | Public entry point |
| `default`, Prometheus server | `ingress`, NGINX | 9113 | Metrics |
| `ingress`, NGINX | api-gateway, orchestrator, `uva`, `vu`, `surf`, dsp-connector | 8080, mesh | The `Ingress` objects of the charts |
| `ingress`, NGINX | Kubernetes API | API server | The controller watches the `Ingress` objects |
| `ingress`, NGINX | `api-gateway` | 8080, mesh | Public API |
| `transfer-process-service` | `api-gateway` | 8080, mesh | A DSP transfer starts a data request (`go/cmd/transfer-process-service/job_execution.go`) |
| `api-gateway` | `uva`, `vu`, `surf` agents | 8080, mesh | Data requests (`go/cmd/api-gateway/requests.go`) |
| `ingress`, NGINX | `orchestrator` | 8080, mesh | Orchestrator API |
| api-gateway, orchestrator, policy enforcer, agents | `core`, RabbitMQ | 5672, mesh | Sidecar messages (`go/cmd/sidecar/config_prod.go`) |
| Job pods (`jobOf`) | `core`, RabbitMQ | 5672 | Job sidecar messages. The job pods are not meshed |
| `default`, Prometheus server | `core`, RabbitMQ | 15692, mesh | Metrics (`charts/core/prometheus-values.yaml`) |
| api-gateway, orchestrator, policy enforcer, agents, catalog-service, negotiation-service, transfer-process-service | `core`, etcd | 2379, mesh | Configuration and state (`etcd.GetEtcdClient`) |
| `core`, etcd | `core`, etcd | 2379, 2380, mesh | etcd cluster members |
| Agents | Kubernetes API | API server | The agent makes the job of each request |
| `ingress`, NGINX | `dsp-connector` | 8080, mesh | DSP endpoints |
| `dsp-connector` | catalog-service, negotiation-service, transfer-process-service | 8080, mesh | Internal APIs (`charts/dsp-connector/values.yaml`) |
| negotiation-service, transfer-process-service | `dsp-connector` | 8080, mesh | DSP messages to the other party (provider endpoint, callback address) |
| `core`, promtail and Grafana | `core`, Loki | 3100, mesh | Log push and log queries |
| `core`, promtail | Kubernetes API | API server | Pod discovery |
| `core`, Grafana | `default`, Prometheus server | 9090, mesh | Data source |
| `core`, Grafana | `linkerd-jaeger`, `component: jaeger` | 16686, mesh | Data source |

All other traffic to and from the DYNAMOS namespaces is blocked. Some examples:

- A pod in `uva` cannot connect to a pod in `vu` or `surf`. The agents exchange data through RabbitMQ only.
- The job pods cannot connect to etcd or to the Kubernetes API.
- RabbitMQ accepts no connection on its management port 15672. Use `kubectl port-forward` (see [Limits](#limits)).
- No DYNAMOS pod can connect to the internet. See [Flows that depend on the installation](#flows-that-depend-on-the-installation).

## Values

Each chart has a `networkPolicy` block in its `values.yaml`:

| Value | Default | Description |
|-------|---------|-------------|
| `networkPolicy.enabled` | `true` | `false`: the chart makes no NetworkPolicy. |
| `networkPolicy.apiServer.cidrs` | `[]` | Addresses of the Kubernetes API, for example `[172.18.0.2/32]`. Empty: Helm reads them from the EndpointSlice `default/kubernetes`. Used by `namespaces`, `core`, `agents` and `thirdparty`. |
| `networkPolicy.apiServer.ports` | `[]` | Ports of the Kubernetes API. Empty: the ports of the same EndpointSlice. With `cidrs` set and no ports: 443 and 6443. |
| `networkPolicy.extraPolicies` | `[]` | More NetworkPolicies. See [Flows that depend on the installation](#flows-that-depend-on-the-installation). |
| `networkPolicy.rabbitmqClients`, `networkPolicy.etcdClients` (`core`) | the DYNAMOS pods | Pods that can connect to RabbitMQ and to etcd. |
| `networkPolicy.jaegerQuery` (`core`) | `linkerd-jaeger`, `component: jaeger`, 16686 | The Jaeger data source of Grafana. |
| `networkPolicy.ingressController.backends` (`namespaces`) | the DYNAMOS backends | Pods that NGINX can connect to. |
| `networkPolicy.callers`, `networkPolicy.agents` (`api-gateway`) | `callers`: transfer-process-service. `agents`: `uva`, `vu`, `surf` | Pods that can call api-gateway in the cluster, and the agents that api-gateway calls. |
| `networkPolicy.callers`, `networkPolicy.internalServices` (`dsp-connector`) | the DSP services | Pods that can call dsp-connector in the cluster, and the internal APIs that it calls. |

A list entry is a peer: a namespace and a pod selector.

```yaml
- namespace: uva
  podSelector: {matchLabels: {app: uva}}
```

`templates/_networkpolicy.tpl` (`dynamos.np.defaults`) also defines where the shared components are. You can change them in the `networkPolicy` block of a chart. For example, if Prometheus is in the namespace `monitoring`:

```yaml
networkPolicy:
  prometheus:
    namespace: monitoring
```

The keys are `dns`, `linkerd`, `tracing`, `prometheus`, `rabbitmq`, `etcd`, `apiGateway`, `dspConnector` and `ingressController`. Set `linkerd.enabled: false` on a cluster without Linkerd. Then the rules do not allow port 4143. Set `tracing.enabled: false` if there is no trace collector.

### The Kubernetes API address

`helm install` and `helm upgrade` read the address from the cluster. `helm template` and `helm lint` have no access to the cluster. They stop with this message:

```
networkPolicy.apiServer.cidrs is empty and Helm cannot read the EndpointSlice default/kubernetes ...
```

In that case, set the address:

```bash
helm template agents charts/agents --set 'networkPolicy.apiServer.cidrs={172.18.0.2/32}'
```

The `Tiltfile` reads the address and sets it for all charts. `configuration/dynamos-configuration.sh` uses `helm upgrade`, so it does not have to set it.

## Flows that depend on the installation

A NetworkPolicy matches IP addresses, not host names. The charts do not know the addresses of external systems. Add a policy for each external system with `networkPolicy.extraPolicies`. Each entry is one NetworkPolicy:

| Key | Required | Description |
|-----|----------|-------------|
| `name` | yes | Name of the NetworkPolicy. |
| `namespace` | no | Default: the namespace of the chart. |
| `podSelector` | no | Default: all pods in the namespace. |
| `ingress` | one of the two | List of NetworkPolicy ingress rules. |
| `egress` | one of the two | List of NetworkPolicy egress rules. |

You need an entry for these flows:

| Flow | Chart |
|------|-------|
| OIDC provider (`AUTH_PROVIDERS` with `oidc`) | `api-gateway`, `orchestrator`, `negotiation-service` |
| did:web hosts (`didWebAllowedHosts`) | `dsp-connector` |
| DSP participants outside this cluster | `negotiation-service`, `transfer-process-service`, `dsp-connector` |
| Secure Token Service (`STS_TOKEN_URL`) | `negotiation-service`, `transfer-process-service` |

Example: api-gateway uses an OIDC provider at the addresses `203.0.113.0/24`:

```yaml
networkPolicy:
  extraPolicies:
    - name: allow-oidc
      podSelector: {matchLabels: {app: api-gateway}}
      egress:
        - to: [{ipBlock: {cidr: 203.0.113.0/24}}]
          ports: [{protocol: TCP, port: 443}]
```

Example: a did:web host in the cluster. The pod `fixture-did` of the DSP demo (`configuration/demo/`) is such a host:

```yaml
networkPolicy:
  extraPolicies:
    - name: did-web-fixture
      podSelector: {matchLabels: {app.kubernetes.io/name: dsp-connector}}
      egress:
        - to: [{podSelector: {matchLabels: {app: fixture-did}}}]
          ports: [{protocol: TCP, port: 80}]
    - name: fixture-did
      podSelector: {matchLabels: {app: fixture-did}}
      ingress:
        - from: [{podSelector: {matchLabels: {app.kubernetes.io/name: dsp-connector}}}]
          ports: [{protocol: TCP, port: 80}]
```

## Add a policy for a new service

1. Write down each flow of the service: source, destination, port and the code that makes the connection. Add the flows to the [traffic matrix](#traffic-matrix).
2. Give the pods a stable label, for example `app.kubernetes.io/name: <service>`. Do not use a label that changes with each release.
3. In the chart of the service, add `templates/_networkpolicy.tpl` (copy it from another chart) and a `networkPolicy` block in `values.yaml`:

   ```yaml
   networkPolicy:
     enabled: true
     extraPolicies: []
   ```

4. Add `templates/networkpolicy.yaml`. Use `charts/catalog-service/templates/networkpolicy.yaml` as an example:

   ```yaml
   {{- if .Values.networkPolicy.enabled }}
   {{- $np := include "dynamos.np.config" . | fromYaml }}
   {{- $ns := .Values.Namespace }}
   {{ include "dynamos.np.namespace" (dict "np" $np "namespace" $ns) }}
   ---
   {{ include "dynamos.np.meta" (dict "name" "my-service" "namespace" $ns) }}
   spec:
     podSelector:
       matchLabels:
         app.kubernetes.io/name: my-service
     policyTypes: [Ingress, Egress]
     ingress:
     {{- include "dynamos.np.rule" (dict "np" $np "dir" "from" "peers" (list $np.dspConnector) "ports" (list 8080) "mesh" true) | nindent 2 }}
     egress:
     {{- include "dynamos.np.to" (dict "np" $np "target" "etcd" "mesh" true) | nindent 2 }}
   {{- include "dynamos.np.extraPolicies" (dict "np" $np "namespace" $ns) }}
   {{- end }}
   ```

   - `dynamos.np.namespace` makes `default-deny` and `base-egress`. Use it one time for each namespace.
   - `dynamos.np.rule` makes one rule from a list of peers and ports. Set `mesh: true` when the server is meshed.
   - `dynamos.np.to` makes an egress rule to a shared component (`rabbitmq`, `etcd`, `apiGateway`, `dspConnector`, `prometheus`, `tracing`).
   - `dynamos.np.apiServer` makes an egress rule to the Kubernetes API.

5. Open the other side of each flow. Each flow needs an egress rule at the source and an ingress rule at the destination. For example, if the service uses etcd, add it to `networkPolicy.etcdClients` in `charts/core/values.yaml`.
6. Do the checks in [Debug a blocked flow](#debug-a-blocked-flow).

### A new agent

A new data steward `<steward>` (lower case) needs these changes, in addition to the steps in [Create Agent](../Develop/Create/Agent.md):

1. The `agents` chart: add a line to `templates/networkpolicy.yaml`:

   ```yaml
   ---
   {{ include "dynamos.np.agent" (dict "root" . "steward" "<steward>") }}
   ```

   `dynamos.np.agent` makes all policies of the namespace: the agent, its job pods, `default-deny` and `base-egress`.
2. `charts/core/values.yaml`: add the agent (`app: <steward>`) to `rabbitmqClients` and `etcdClients`, and the job pods (`jobOf: <steward>`) to `rabbitmqClients`.
3. `charts/api-gateway/values.yaml`: add the agent to `networkPolicy.agents`.
4. `charts/namespaces/values.yaml`: add the agent to `networkPolicy.ingressController.backends`.

## Debug a blocked flow

A blocked connection does not get an error. It waits until the client stops. Typical log lines are `i/o timeout`, `context deadline exceeded` or `TIMEOUT`. A `connection refused` error shows that the network allowed the connection and that no process listens on the port.

Do these steps:

1. Find the policies of the source and the destination:

   ```bash
   kubectl get networkpolicy -A -l app.kubernetes.io/part-of=dynamos
   kubectl describe networkpolicy -n <namespace> <name>
   ```

2. Make sure that the labels of the pods match the selectors:

   ```bash
   kubectl get pods -n <namespace> --show-labels
   ```

3. Find the port that is used on the network. When both pods are meshed, it is 4143, not the port of the application.
4. Test the connection from a pod with the same labels as the source pod. A pod without these labels gets only `default-deny` and `base-egress`:

   ```bash
   kubectl run -n uva np-test --restart=Never \
     --image=registry.k8s.io/e2e-test-images/agnhost:2.47 \
     --labels=jobOf=uva --command -- sleep 600
   kubectl exec -n uva np-test -- /agnhost connect rabbitmq.core.svc.cluster.local:5672 --timeout=2s
   kubectl delete pod -n uva np-test
   ```

   No output means that the connection works. `TIMEOUT` means that a policy blocks it.

5. To make sure that a policy causes the problem, render the chart with `networkPolicy.enabled=false` in a test cluster. Then do the test again. Do not keep the policies off. Find the missing flow, add it to the traffic matrix and add a rule for it.

## Limits

- **The CNI must enforce the policies.** Without such a CNI, Kubernetes accepts the policies but ignores them. kindnet enforces them from kind v0.24.0. Calico and Cilium also enforce them.
- **Traffic to the local node in kind.** kindnet does not check the traffic from a pod to the node that the pod runs on. In a one-node kind cluster, this includes the Kubernetes API. Thus the `apiServer` rules have no effect there. A CNI such as Calico or Cilium enforces them.
- **The proxy port.** The ingress rules to a meshed server allow port 4143 for all the allowed clients. A NetworkPolicy cannot limit a meshed client to one application port behind the proxy. Use a Linkerd `Server` and `AuthorizationPolicy` for that, as the DSP charts do.
- **NodePorts.** The policies block the NodePorts of the DYNAMOS Services, for example Grafana (30001), Loki (30004) and etcd (30005). Use `kubectl port-forward`. A port-forward does not go through the pod network, so the policies do not block it. The kubelet health checks also continue to work.

  ```bash
  kubectl port-forward -n core svc/grafana 30001:3000   # http://localhost:30001/grafana/
  kubectl port-forward -n core svc/etcd 2379:2379       # etcdctl --endpoints=http://localhost:2379
  ```

## Local cluster

`./dynamos-dev.sh up` makes a kind cluster with kind `v0.29.0`. Its kindnet enforces NetworkPolicies. A cluster made with an older version of the script does not enforce them. `up` then shows a warning. Make the cluster again:

```bash
./dynamos-dev.sh reset
./dynamos-dev.sh up
tilt up
```

The reset deletes all data of the cluster.
