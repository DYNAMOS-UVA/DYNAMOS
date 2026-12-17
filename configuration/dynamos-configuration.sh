#!/bin/bash

set -e

# ---------------------------------------------------------------------------
# Environment
# ---------------------------------------------------------------------------
# Load .env from the repo root if present (works both on the host and inside
# the dev container where the repo is mounted at /workspace).
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/.." && pwd)"

if [[ -f "${REPO_ROOT}/.env" ]]; then
    set -a
    # shellcheck source=/dev/null
    source "${REPO_ROOT}/.env"
    set +a
fi

# DYNAMOS_ROOT      – path to the repo inside the current shell (charts, config).
#                    Defaults to /workspace (the dev-container mount point).
# DYNAMOS_HOST_ROOT – path to the repo as seen by the Kubernetes node (host
#                    machine). Only differs from DYNAMOS_ROOT when running from
#                    inside the dev container. Loaded from .env automatically,
#                    or set manually before running:
#   export DYNAMOS_HOST_ROOT=/home/youruser/Development/Go/DYNAMOS
echo "Setting up paths..."
DYNAMOS_ROOT="${DYNAMOS_ROOT:-/workspace}"
DYNAMOS_HOST_ROOT="${DYNAMOS_HOST_ROOT:-${DYNAMOS_ROOT}}"

if [[ "${DYNAMOS_HOST_ROOT}" == "/workspace" ]]; then
    echo "WARNING: DYNAMOS_HOST_ROOT is '/workspace'. If running inside the dev"
    echo "         container, set DYNAMOS_HOST_ROOT to the repo path on the HOST"
    echo "         machine (e.g. via .env) so Kubernetes hostPath mounts work."
fi

# ---------------------------------------------------------------------------
# Paths
# ---------------------------------------------------------------------------
charts_path="${DYNAMOS_ROOT}/charts"
core_chart="${charts_path}/core"
namespace_chart="${charts_path}/namespaces"
orchestrator_chart="${charts_path}/orchestrator"
agents_chart="${charts_path}/agents"
catalog_service_chart="${charts_path}/catalog-service"
negotiation_service_chart="${charts_path}/negotiation-service"
transfer_process_service_chart="${charts_path}/transfer-process-service"
dsp_connector_chart="${charts_path}/dsp-connector"
ttp_chart="${charts_path}/thirdparty"
api_gw_chart="${charts_path}/api-gateway"

config_path="${DYNAMOS_ROOT}/configuration"
k8s_service_files="${config_path}/k8s_service_files"
etcd_launch_files="${config_path}/etcd_launch_files"

rabbit_definitions_file="${k8s_service_files}/definitions.json"
example_definitions_file="${k8s_service_files}/definitions_example.json"

# ---------------------------------------------------------------------------
# Kubernetes cluster
# ---------------------------------------------------------------------------
echo "Checking Kubernetes cluster..."
if ! kubectl config get-contexts kind-dynamos &>/dev/null; then
    echo "  No 'kind-dynamos' context found. Creating kind cluster 'dynamos'..."
    kind create cluster --name dynamos --wait 60s
else
    echo "  Cluster reachable."
fi
# Every kubectl/helm call below this point relies on kubectl's own current
# context rather than passing --context explicitly - live-found, issue #94:
# with a second kind cluster (kind-mvd) also registered and left as
# "current" by an unrelated session, the OLD check here
# ("kubectl cluster-info", which only asks "is *some* cluster reachable",
# not "is *this* cluster reachable") silently passed against kind-mvd, and
# every helm/kubectl call that followed deployed DYNAMOS's entire stack
# into the wrong cluster. Pinning the context explicitly here, once, is
# what the rest of this script's own implicit-context calls actually need.
kubectl config use-context kind-dynamos >/dev/null

# ---------------------------------------------------------------------------
# RabbitMQ definitions
# ---------------------------------------------------------------------------
# The definitions have the exchanges and queues, but no users.
# scripts/auth-secrets.sh (below, after the core install) creates one
# RabbitMQ user per service and removes the old shared users.
cp "$example_definitions_file" "$rabbit_definitions_file"
echo "definitions_example.json copied over definitions.json to ensure a clean file"

# The namespaces chart still makes the old "rabbit" Secret. No service
# uses it; it gets a random value.
rabbit_pw=$(openssl rand -hex 16)

# ---------------------------------------------------------------------------
# Helm installs
# ---------------------------------------------------------------------------
echo "Installing namespaces..."
helm upgrade -i -f ${namespace_chart}/values.yaml namespaces ${namespace_chart} --set secret.password=${rabbit_pw}

echo "Preparing PVC"
{
    cd ${DYNAMOS_ROOT}/configuration
    ./fill-rabbit-pvc.sh
}

echo "Installing Prometheus..."
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update
helm upgrade -i -f "${core_chart}/prometheus-values.yaml" prometheus prometheus-community/prometheus

echo "Installing NGINX..."
# Drop the controller Deployment first so a stale kubectl-patch field owner
# doesn't conflict with helm's server-side apply.
kubectl delete deployment nginx-nginx-ingress-controller -n ingress --ignore-not-found
# This chart's own packaged values.schema.json pulls in an external $ref
# (raw.githubusercontent.com/nginxinc/kubernetes-json-schema) on every
# single helm install/upgrade - genuinely flaky, real (sustained, not just
# a blip - 5 retries 10s apart all hit it) GitHub rate-limiting (429) under
# repeated invocation across a long session. --skip-schema-validation is a
# real helm flag (v3.15+): our own values.yaml already matches this
# chart's real schema, this only skips re-fetching a remote copy of it to
# check that again. Live-found running setup-demos.sh for real, issue
# #94/#93 shared setup.
helm upgrade -i -f "${core_chart}/ingress-values.yaml" nginx oci://ghcr.io/nginxinc/charts/nginx-ingress -n ingress --version 0.18.0 --skip-schema-validation

echo "Re-enabling NGINX snippets..."
if ! kubectl get deployment nginx-nginx-ingress-controller -n ingress \
    -o jsonpath='{.spec.template.spec.containers[0].args}' | grep -q -- '-enable-snippets=true'; then
  kubectl patch deployment nginx-nginx-ingress-controller -n ingress \
    --type=json \
    -p='[{"op":"add","path":"/spec/template/spec/containers/0/args/-","value":"-enable-snippets=true"}]'
else
  echo "Snippets already enabled, skipping."
fi

echo "Installing Gateway API CRDs (required by Linkerd)..."
kubectl apply -f https://github.com/kubernetes-sigs/gateway-api/releases/download/v1.2.1/standard-install.yaml

if kubectl get namespace linkerd &>/dev/null; then
    echo "Linkerd already installed — upgrading..."
    linkerd upgrade --crds | kubectl apply -f -
    linkerd upgrade --set proxyInit.runAsRoot=true | kubectl apply -f -
else
    echo "Installing Linkerd CRDs..."
    linkerd install --crds | kubectl apply -f -
    echo "Installing Linkerd control plane..."
    linkerd install --set proxyInit.runAsRoot=true | kubectl apply -f -
fi
linkerd check

echo "Installing/upgrading Linkerd Jaeger..."
# The linkerd-jaeger extension is deprecated upstream (unmaintained since
# Linkerd 2.19, https://linkerd.io/2-edge/tasks/jaeger-extension-migration/)
# and its CLI plugin binary (linkerd-jaeger) is no longer published for
# current edge releases - `linkerd jaeger install` fails with "unknown
# command" when it's absent from PATH. Non-fatal: this is optional tracing
# infra, unrelated to DYNAMOS's own services, and (if already installed from
# an earlier run) stays running untouched either way.
if command -v linkerd-jaeger &>/dev/null; then
    linkerd jaeger install | kubectl apply -f -
else
    echo "  linkerd-jaeger CLI extension not found on PATH - skipping (deprecated upstream, optional tracing infra)."
    # charts/core's own jaeger-nodeport.yaml (Service + ServerAuthorization)
    # targets this namespace unconditionally, regardless of whether the
    # actual Jaeger collector is installed - on a cluster that's never been
    # truly recreated from scratch, this namespace already existed from
    # whenever `linkerd jaeger install` last ran for real, silently masking
    # that the namespaces chart itself never creates it. Live-found on a
    # genuine from-scratch `kind create cluster`, issue #94: "core" install
    # failed outright with "namespaces \"linkerd-jaeger\" not found".
    kubectl create namespace linkerd-jaeger --dry-run=client -o yaml | kubectl apply -f - >/dev/null
fi

# RabbitMQ (core chart) does not start without its Erlang cookie, so make
# the Secrets first. This step does not need a running broker.
echo "Installing auth keys and Secrets..."
"${DYNAMOS_ROOT}/scripts/auth-secrets.sh" secrets

echo "Installing DYNAMOS core..."
helm upgrade -i -f ${core_chart}/values.yaml core ${core_chart} --set hostPath=${DYNAMOS_HOST_ROOT}

# One RabbitMQ user per service. The script waits until RabbitMQ is ready.
# It does not replace existing keys or passwords.
echo "Configuring the RabbitMQ users..."
"${DYNAMOS_ROOT}/scripts/auth-secrets.sh"

echo "Installing orchestrator layer..."
helm upgrade -i -f "${orchestrator_chart}/values.yaml" orchestrator ${orchestrator_chart}

sleep 1

echo "Installing agents layer..."
helm upgrade -i -f "${agents_chart}/values.yaml" agents ${agents_chart}

sleep 1

echo "Installing catalog-service layer..."
helm upgrade -i -f "${catalog_service_chart}/values.yaml" catalog-service ${catalog_service_chart}

sleep 1

echo "Installing negotiation-service layer..."
helm upgrade -i -f "${negotiation_service_chart}/values.yaml" negotiation-service ${negotiation_service_chart}

sleep 1

echo "Installing transfer-process-service layer..."
helm upgrade -i -f "${transfer_process_service_chart}/values.yaml" transfer-process-service ${transfer_process_service_chart}

sleep 1

echo "Installing dsp-connector layer..."
helm upgrade -i -f "${dsp_connector_chart}/values.yaml" dsp-connector ${dsp_connector_chart}

sleep 1

echo "Installing thirdparty layer..."
helm upgrade -i -f "${ttp_chart}/values.yaml" surf ${ttp_chart}

sleep 1

echo "Installing api gateway..."
helm upgrade -i -f "${api_gw_chart}/values.yaml" api-gateway ${api_gw_chart}

exit 0
