{{/*
DYNAMOS NetworkPolicy helpers. The same file is in every chart that makes
NetworkPolicies (namespaces, core, orchestrator, api-gateway, agents,
thirdparty, catalog-service, negotiation-service, transfer-process-service,
dsp-connector). Change all copies together.

Each chart makes, for each namespace that it owns:
  - "default-deny": no ingress and no egress for all pods,
  - "base-egress": DNS, the Linkerd control plane and the trace collector,
  - one policy for each workload, with only the flows that it needs.

Values (all keys are optional, except where a chart says otherwise):

  networkPolicy:
    enabled: true               false: the chart makes no NetworkPolicy
    apiServer:                  Kubernetes API, for pods that use it
      cidrs: []                 empty: Helm reads the addresses from the
                                EndpointSlice default/kubernetes. helm
                                template cannot do that: set them there.
      ports: []                 empty: the ports of that EndpointSlice
                                (with cidrs set: 443 and 6443)
    extraPolicies: []           more NetworkPolicies, see dynamos.np.extraPolicies
    dns, linkerd, tracing, prometheus, rabbitmq, etcd, apiGateway,
    dspConnector, ingressController:
                                where these components are, see
                                dynamos.np.defaults

A peer is {namespace: <name>, podSelector: <label selector>}. The
namespace is matched on the label kubernetes.io/metadata.name.

See docs/development_guide/NetworkPolicies/README.md.
*/}}

{{- define "dynamos.np.defaults" -}}
dns:
  namespace: kube-system
  podSelector:
    matchLabels:
      k8s-app: kube-dns
linkerd:
  enabled: true
  namespace: linkerd
  # identity (8080), destination (8086) and policy (8090).
  ports: [8080, 8086, 8090]
  # A meshed client connects to this port of a meshed server, not to the
  # port of the application.
  proxyInboundPort: 4143
tracing:
  enabled: true
  namespace: linkerd-jaeger
  podSelector:
    matchLabels:
      component: collector
  # OpenCensus (Go services, Linkerd proxies) and OTLP (Python services).
  ports: [55678, 4317]
prometheus:
  namespace: default
  podSelector:
    matchLabels:
      app.kubernetes.io/name: prometheus
      app.kubernetes.io/component: server
  ports: [9090]
rabbitmq:
  namespace: core
  podSelector:
    matchLabels:
      app: rabbitmq
  ports: [5672]
etcd:
  namespace: core
  podSelector:
    matchLabels:
      app: etcd
  ports: [2379]
apiGateway:
  namespace: api-gateway
  podSelector:
    matchLabels:
      app: api-gateway
  ports: [8080]
dspConnector:
  namespace: dsp-connector
  podSelector:
    matchLabels:
      app.kubernetes.io/name: dsp-connector
  ports: [8080]
ingressController:
  namespace: ingress
  podSelector:
    matchLabels:
      app.kubernetes.io/name: nginx-ingress
apiServer:
  cidrs: []
  ports: []
extraPolicies: []
{{- end -}}

{{/*
dynamos.np.config: the defaults merged with .Values.networkPolicy, as YAML.
  {{- $np := include "dynamos.np.config" . | fromYaml }}
*/}}
{{- define "dynamos.np.config" -}}
{{- $defaults := include "dynamos.np.defaults" . | fromYaml -}}
{{- toYaml (mergeOverwrite $defaults (deepCopy (.Values.networkPolicy | default dict))) -}}
{{- end -}}

{{/* dynamos.np.meta: name, namespace and labels. dict: name, namespace */}}
{{- define "dynamos.np.meta" -}}
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: {{ .name }}
  namespace: {{ .namespace }}
  labels:
    app.kubernetes.io/part-of: dynamos
    app.kubernetes.io/component: network-policy
{{- end -}}

{{/* dynamos.np.peer: one peer. Argument: {namespace, podSelector} */}}
{{- define "dynamos.np.peer" -}}
- namespaceSelector:
    matchLabels:
      kubernetes.io/metadata.name: {{ required "a networkPolicy peer needs a namespace" .namespace | quote }}
  podSelector:
    {{- toYaml (required "a networkPolicy peer needs a podSelector" .podSelector) | nindent 4 }}
{{- end -}}

{{/* dynamos.np.peers: a list of peers. */}}
{{- define "dynamos.np.peers" -}}
{{- range . }}
{{ include "dynamos.np.peer" . }}
{{- end }}
{{- end -}}

{{/*
dynamos.np.ports: TCP ports. dict:
  np     the merged config
  ports  list of ports
  mesh   true: also the Linkerd proxy inbound port (the server is meshed)
*/}}
{{- define "dynamos.np.ports" -}}
{{- range .ports }}
- protocol: TCP
  port: {{ . }}
{{- end }}
{{- if and .mesh .np.linkerd.enabled }}
- protocol: TCP
  port: {{ .np.linkerd.proxyInboundPort }}
{{- end }}
{{- end -}}

{{/*
dynamos.np.rule: one ingress or egress rule. dict:
  np, ports, mesh  see dynamos.np.ports
  dir              "from" (ingress) or "to" (egress)
  peers            list of peers
*/}}
{{- define "dynamos.np.rule" -}}
- {{ .dir }}:
  {{- include "dynamos.np.peers" .peers | trim | nindent 2 }}
  ports:
  {{- include "dynamos.np.ports" . | trim | nindent 2 }}
{{- end -}}

{{/*
dynamos.np.to: egress rule to a component of dynamos.np.defaults (a peer
with ports). dict: np, target (for example "rabbitmq"), mesh
*/}}
{{- define "dynamos.np.to" -}}
{{- $t := index .np .target -}}
{{ include "dynamos.np.rule" (dict "np" .np "dir" "to" "peers" (list $t) "ports" $t.ports "mesh" .mesh) }}
{{- end -}}

{{/*
dynamos.np.namespace: "default-deny" and "base-egress" for one namespace.
dict: np, namespace
*/}}
{{- define "dynamos.np.namespace" -}}
{{- $np := .np -}}
{{ include "dynamos.np.meta" (dict "name" "default-deny" "namespace" .namespace) }}
spec:
  podSelector: {}
  policyTypes: [Ingress, Egress]
---
{{ include "dynamos.np.meta" (dict "name" "base-egress" "namespace" .namespace) }}
spec:
  podSelector: {}
  policyTypes: [Egress]
  egress:
  # DNS
  - to:
    {{- include "dynamos.np.peer" $np.dns | nindent 4 }}
    ports:
    - protocol: UDP
      port: 53
    - protocol: TCP
      port: 53
  {{- if $np.linkerd.enabled }}
  # Linkerd proxy: certificates, service discovery and policy
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: {{ $np.linkerd.namespace | quote }}
      podSelector:
        matchExpressions:
        - key: linkerd.io/control-plane-component
          operator: In
          values: [identity, destination]
    ports:
    {{- include "dynamos.np.ports" (dict "np" $np "ports" $np.linkerd.ports) | trim | nindent 4 }}
  {{- end }}
  {{- if $np.tracing.enabled }}
  # Traces
  {{- include "dynamos.np.to" (dict "np" $np "target" "tracing" "mesh" true) | nindent 2 }}
  {{- end }}
{{- end -}}

{{/*
dynamos.np.apiServer: egress rule to the Kubernetes API. Argument: np.
Fails when it cannot find the address.
*/}}
{{- define "dynamos.np.apiServer" -}}
{{- $cidrs := .apiServer.cidrs | default list -}}
{{- $ports := .apiServer.ports | default list -}}
{{- if not $cidrs -}}
{{- $slice := lookup "discovery.k8s.io/v1" "EndpointSlice" "default" "kubernetes" -}}
{{- range ($slice.endpoints | default list) -}}
{{- range .addresses -}}
{{- $cidrs = append $cidrs (printf "%s/%s" . (ternary "128" "32" (contains ":" .))) -}}
{{- end -}}
{{- end -}}
{{- if not $ports -}}
{{- range ($slice.ports | default list) -}}
{{- $ports = append $ports .port -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- if not $cidrs -}}
{{- fail "networkPolicy.apiServer.cidrs is empty and Helm cannot read the EndpointSlice default/kubernetes (helm template, helm lint). Set networkPolicy.apiServer.cidrs, for example --set 'networkPolicy.apiServer.cidrs={172.18.0.2/32}', or set networkPolicy.enabled=false." -}}
{{- end -}}
{{- if not $ports -}}
{{- $ports = list 443 6443 -}}
{{- end -}}
- to:
  {{- range $cidrs }}
  - ipBlock:
      cidr: {{ . | quote }}
  {{- end }}
  ports:
  {{- range $ports }}
  - protocol: TCP
    port: {{ . }}
  {{- end }}
{{- end -}}

{{/*
dynamos.np.extraPolicies: the NetworkPolicies in networkPolicy.extraPolicies.
Use them for flows that depend on the installation, for example external
DSP participants, an OIDC provider or a did:web host. Each entry:

  - name: allow-oidc            required
    namespace: api-gateway      default: the namespace of the chart
    podSelector: {}             default: all pods in the namespace
    ingress: []                 NetworkPolicyIngressRule list (optional)
    egress: []                  NetworkPolicyEgressRule list (optional)

dict: np, namespace (the default namespace)
*/}}
{{- define "dynamos.np.extraPolicies" -}}
{{- $defaultNamespace := .namespace -}}
{{- range .np.extraPolicies }}
{{- if not (or (hasKey . "ingress") (hasKey . "egress")) }}
{{- fail (printf "networkPolicy.extraPolicies %q: set ingress, egress or both" .name) }}
{{- end }}
---
{{ include "dynamos.np.meta" (dict "name" (required "networkPolicy.extraPolicies[].name is required" .name) "namespace" (.namespace | default $defaultNamespace)) }}
spec:
  podSelector:
    {{- toYaml (.podSelector | default dict) | nindent 4 }}
  policyTypes:
  {{- if hasKey . "ingress" }}
  - Ingress
  {{- end }}
  {{- if hasKey . "egress" }}
  - Egress
  {{- end }}
  {{- with .ingress }}
  ingress:
    {{- toYaml . | nindent 4 }}
  {{- end }}
  {{- with .egress }}
  egress:
    {{- toYaml . | nindent 4 }}
  {{- end }}
{{- end }}
{{- end -}}

{{/*
dynamos.np.agent: the policies of one agent namespace (agents and
thirdparty charts). dict: root (the chart context), steward (lower case,
also the namespace)
  - the agent (app: <steward>): called by api-gateway and the ingress
    controller; uses RabbitMQ, etcd and the Kubernetes API (it makes Jobs).
  - the job pods (jobOf: <steward>, set by go/cmd/agent/deploy_job.go): use
    RabbitMQ only. They are not meshed.
*/}}
{{- define "dynamos.np.agent" -}}
{{- $np := include "dynamos.np.config" .root | fromYaml -}}
{{- $ns := .steward -}}
{{- $http := list 8080 -}}
{{ include "dynamos.np.namespace" (dict "np" $np "namespace" $ns) }}
---
{{ include "dynamos.np.meta" (dict "name" $ns "namespace" $ns) }}
spec:
  podSelector:
    matchLabels:
      app: {{ $ns }}
  policyTypes: [Ingress, Egress]
  ingress:
  {{- include "dynamos.np.rule" (dict "np" $np "dir" "from" "peers" (list $np.apiGateway $np.ingressController) "ports" $http "mesh" true) | nindent 2 }}
  egress:
  {{- include "dynamos.np.to" (dict "np" $np "target" "rabbitmq" "mesh" true) | nindent 2 }}
  {{- include "dynamos.np.to" (dict "np" $np "target" "etcd" "mesh" true) | nindent 2 }}
  {{- include "dynamos.np.apiServer" $np | nindent 2 }}
---
{{ include "dynamos.np.meta" (dict "name" (printf "%s-jobs" $ns) "namespace" $ns) }}
spec:
  podSelector:
    matchLabels:
      jobOf: {{ $ns }}
  policyTypes: [Ingress, Egress]
  egress:
  {{- include "dynamos.np.to" (dict "np" $np "target" "rabbitmq" "mesh" false) | nindent 2 }}
{{- end -}}
