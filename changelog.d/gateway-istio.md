### Added
- `catalogs/cluster_base/gateway_istio` creates the cluster's shared Gateway API Gateway,
  `gateway-system/ccl-gateway`, which istiod serves. It has one HTTP listener on port 80 and
  accepts routes and ListenerSets from every namespace, for deployments to use; no chart
  attaches to it yet. Its Service is labelled as LoadBalancer `gateway`, so the control plane
  publishes `*.gateway.<domain>`. istiod scales it from 4 to 180 replicas with a
  PodDisruptionBudget of 50%, the settings `ingress_nginx` uses. `cluster_base.Components()`
  installs it after `istio`.

### Changed
- `catalogs/namespace_base` admits traffic from the shared Gateway's pods in its
  NetworkPolicy, and from `gateway-system` in its AuthorizationPolicy, so the Gateway can
  reach the namespace's pods. Its NetworkPolicy also lets the namespace's pods reach the
  Gateway's pods, which a call to a deployment's public host in the same cluster reaches when
  the LoadBalancer reports an IP.
