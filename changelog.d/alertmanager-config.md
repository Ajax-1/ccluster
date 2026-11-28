### Fixed
- `catalogs/cluster_base/kube_prometheus_stack` drops its empty `alertmanager.config`
  override (`route: {}`, `receivers: []`) so upstream's default no-op configuration
  stays intact and the Alertmanager StatefulSet reconciles on a fresh install.
