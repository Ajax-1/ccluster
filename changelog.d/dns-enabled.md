### Changed
- **Breaking:** The cp operator writes a `DNSEndpoint` for each `CCLInfraPlane` only with
  `--dns-enabled` (`CCLUSTER_DNS_ENABLED`), off by default. Without it, it writes none,
  deletes those it wrote earlier, and reports `DNSReady` `False/DNSDisabled`, so an
  external-dns that reads DNSEndpoints in every namespace no longer publishes records for
  a control plane that never turned DNS on. Any release that publishes DNS must set
  `CCLUSTER_DNS_ENABLED=true`, through `manager.envOverrides.CCLUSTER_DNS_ENABLED` in the
  chart, as [Installation: DNS](docs/installation.md#dns) now does. That covers the chart's
  external-dns and an external-dns of your own that reads the namespace
  `CCLUSTER_DNS_ENDPOINT_NAMESPACE` names. Otherwise the upgrade deletes the DNSEndpoints,
  and an external-dns running with `policy: sync`, as the chart's does, withdraws the
  records. `make deploy-cp DNS=true` sets `external-dns.enabled` and `CCLUSTER_DNS_ENABLED`
  together.
