### Fixed
- `inference_deployment` scaled out at half its `hpa.averageValue`. Two jobs scrape each
  Envoy sidecar, the chart's ServiceMonitor and the `envoy-stats-monitor` PodMonitor of
  `cluster_base`'s `kube_prometheus_stack`, and the KEDA scale-up query summed both, so it
  counted every request in flight twice. The query now takes the maximum per pod before
  it sums.
