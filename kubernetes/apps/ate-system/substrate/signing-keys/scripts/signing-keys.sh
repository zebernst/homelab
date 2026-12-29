#!/usr/bin/env bash
# Creates the keys Substrate signs its internal identities with. Existing keys are kept.
set -euo pipefail

cd /tmp
export HOME=/tmp
curl -fsSL -o kubectl-ate \
  "https://github.com/kagent-dev/substrate/releases/download/${SUBSTRATE_VERSION}/kubectl-ate-linux-amd64"
echo "${KUBECTL_ATE_SHA256}  kubectl-ate" | sha256sum -c -
chmod +x kubectl-ate

NAMESPACE=ate-system

missing() {
  [ -z "$(kubectl get secret "$1" --namespace="$NAMESPACE" --ignore-not-found --output=name)" ]
}

ca_pool() {
  if missing "$1"; then
    ./kubectl-ate admin make-ca-pool --ca-id=1 --key-type=ECDSAP384 --validity=87600h \
      --secret-namespace="$NAMESPACE" --name="$1"
  fi
}

ca_pool service-dns-ca-pool
ca_pool postgres-ca-pool
ca_pool pod-identity-ca-pool
ca_pool actor-id-ca-pool
ca_pool egress-mitm-ca-pool

if missing actor-id-jwt-pool; then
  ./kubectl-ate admin make-jwt-pool --key-id=1 --secret-namespace="$NAMESPACE" --name=actor-id-jwt-pool
fi

if missing actor-id-ca-certs; then
  {
    echo "-----BEGIN CERTIFICATE-----"
    kubectl get secret actor-id-ca-pool --namespace="$NAMESPACE" --output=jsonpath='{.data.pool}' |
      base64 -d | jq -r '.CAs[0].RootCertificateDER' | fold -w 64
    echo "-----END CERTIFICATE-----"
  } >ca.crt
  kubectl create secret generic actor-id-ca-certs --namespace="$NAMESPACE" --from-file=ca.crt
fi
