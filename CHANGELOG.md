# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project aims to adhere to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
Changes merged since the latest release are in [`changelog.d/`](changelog.d/), one file per
pull request, until a release collects them here.

## [0.1.1] - 2026-12-01

### Added
- `catalogs/cluster_base/gateway_api` installs the Gateway API v1.6.1 standard-channel CRDs and
  Gateway API's safe-upgrades ValidatingAdmissionPolicy, through Envoy Gateway's CRD-only
  `gateway-crds-helm` chart v1.10.0. v1.6.1 is the version istiod 1.32 is built against. It
  takes no values. `cluster_base.Components()` installs it before `istio`, so istiod serves
  Gateway API from the start. Where it is installed, it is the only installer of these CRDs:
  another chart that bundles them, such as Envoy Gateway's `gateway-helm`, must be installed
  with its CRDs turned off, and a cluster whose CRDs come from elsewhere leaves the component
  out. Removing the component deletes the CRDs and every Gateway API object in the cluster.
- `catalogs/cluster_base/external_secrets` installs the External Secrets Operator
  (upstream chart 2.15.0): its CRDs, controller, webhook and cert-controller, with two
  controller and two webhook replicas. It creates no SecretStore or ClusterSecretStore.
  A cluster that already runs ESO leaves the chart out of its component set. The ip
  operator verifies ESO like every other cluster_base component, whoever installed it:
  `Verified` stays False until ESO serves `external-secrets.io/v1` and its webhook has a
  ready endpoint. The ip operator's ClusterRole now reads ValidatingWebhookConfigurations
  and ExternalSecrets.
- `catalogs/cluster_base/dynamo_platform` installs the NVIDIA Dynamo platform (upstream
  chart 1.5.1): the Dynamo operator that serves `dynamo_deployment`'s
  `DynamoGraphDeployment`, and its NATS event plane, configured as the legacy platform's
  production clusters run it. NATS keeps a 10Gi JetStream volume on the default
  StorageClass. Grove (v0.1.0-alpha.13, the chart's bundled subchart) is off; when it is
  turned on, Argo CD owns the `grove.io` CRDs, so Grove's CRD installer stays off, and
  Grove's operator creates its own webhook certificate Secret.
  `cluster_base.Components()` installs it last.
- `catalogs/cluster_base/cert_manager` takes `cert-manager.config.gatewayAPI.enabled`
  (`CertManager.Config.GatewayAPI`), which turns on cert-manager's Gateway API support, needed
  for ACME HTTP-01 through a Gateway. It is off by default. Turn it on only where the Gateway
  API CRDs are installed: without them the cert-manager controller exits at startup.
- The ip operator verifies `cert_manager`: `Verified` stays False until every
  ValidatingWebhookConfiguration registering the webhook `webhook.cert-manager.io` has an
  injected CA bundle and a Service with a ready endpoint, the CRDs of Certificates,
  Issuers and ClusterIssuers exist, and a controller holds the Lease
  `cert-manager-controller` and has renewed it lately. A configuration left behind by an
  earlier install fails the check, because the API server calls it too. The webhook is
  found by that entry name and followed to its Service, so cert-manager passes under any
  release name or namespace.
- The ip operator verifies `argo_rollouts`: `Verified` stays False until the
  CustomResourceDefinition `rollouts.argoproj.io`, the kind inference deployments render,
  exists, and a controller holds the `argo-rollouts-controller-lock` Lease and renewed it
  within its lease duration plus 30 seconds. CRDs left behind by an uninstall therefore
  do not pass. Both are found by name, so an Argo Rollouts installed by other means
  passes too, provided its controller runs leader election. The ip operator's
  ClusterRole now reads CustomResourceDefinitions, of which it caches only metadata, and
  lists Leases, which it reads from the API server by name and never caches.
- The ip operator verifies `kai_scheduler`: `Verified` stays False until the KAI Config
  `kai-config` exists and names the scheduler `kai-scheduler`, the `schedulerName` the
  deployments charts default to; an unset name is KAI's default, `kai-scheduler`. The
  Config and every SchedulingShard must also report `Available` for their current
  generation, as the KAI operator sets it once the components it deploys, the
  schedulers among them, are available, and at least one SchedulingShard must exist.
  The ip operator's ClusterRole now reads KAI Configs and SchedulingShards.
- The ip operator verifies `keda`: `Verified` stays False until the CustomResourceDefinition
  `scaledobjects.keda.sh`, the kind inference and dynamo deployments render, exists, an
  operator holds KEDA's leader-election Lease `operator.keda.sh` and has renewed it
  lately, and the APIService `v1beta1.external.metrics.k8s.io`, which the HPAs KEDA
  creates read, is Available.
- The ip operator verifies `final_stack`: `Verified` stays False until the cert-manager
  ClusterIssuer `acme-ca`, which the inference and dynamo Ingresses request, reports
  Ready for its current spec. For the chart's ACME issuer that means cert-manager
  accepted the issuer and registered its account with Let's Encrypt, so a cluster that
  cannot reach Let's Encrypt fails. An `acme-ca` issuer of another type passes too. The
  ip operator's ClusterRole now reads ClusterIssuers.
- The cp operator honors `proxyUrl` in an infra-plane credentials Secret's `config` when
  writing and watching `CCLClusterConfig`.
- Go: `Client.CheckInfraPlane` in `pkg/cclclient` dry-runs the `CCLInfraPlane`
  `ApplyInfraPlane` writes, so the API server checks it without anything being written.

### Changed
- **Breaking:** `catalogs/cluster_base/cert_manager` upgrades cert-manager from v1.14.5 to
  v1.21.3, which supports Kubernetes 1.33 to 1.36, and installs its CRDs with `crds.enabled`
  instead of the deprecated `installCRDs`. An existing install moves seven minor versions in
  one sync, although upstream recommends upgrading one minor version at a time. Upstream
  changes in between include
  `Certificate.spec.privateKey.rotationPolicy` defaulting to `Always` (v1.18), and HTTP-01
  solver Ingresses using `pathType: Exact` (v1.18), which ingress-nginx rejects when its
  `strict-validate-path-type` option is on; the `ACMEHTTP01IngressPathTypeExact` feature gate
  turns that off.
- **Breaking:** deleting `catalogs/cluster_base/cert_manager` leaves its CRDs (`crds.keep`),
  so Certificates and Issuers survive it.
- **Breaking:** cert-manager's chart rejects unknown values, so a misspelled key under
  `cert-manager` fails the Argo CD render, although ccluster's value validation accepts it.

### Fixed
- `inference_deployment` scaled out at half its `hpa.averageValue`. Two jobs scrape each
  Envoy sidecar, the chart's ServiceMonitor and the `envoy-stats-monitor` PodMonitor of
  `cluster_base`'s `kube_prometheus_stack`, and the KEDA scale-up query summed both, so it
  counted every request in flight twice. The query now takes the maximum per pod before
  it sums.
- `dynamo_deployment` health reports a DynamoGraphDeployment whose current spec failed to
  reconcile as `Degraded`, with the `Ready` condition's reason. A failed reconcile moves the
  `Ready` condition's `observedGeneration` but not `status.observedGeneration`, so the graph
  stayed `Progressing` with no reason. The rollout still waits on a `Degraded` graph.
- The control-plane operator could be OOMKilled at its 128Mi memory limit on a cluster
  with many Secrets or Argo CD Applications, including ones ccluster does not manage. The
  cp chart now gives the manager a 128Mi request and a 512Mi limit. Both operators now
  set the Go runtime's memory limit to 90% of their container's, unless `GOMEMLIMIT` is
  set, and their caches no longer keep `managedFields`.
- In the Go CLI, `ccluster register` has the control plane check the `CCLInfraPlane`,
  its name included, before creating the cluster-admin ServiceAccount, binding and token
  on the infra-plane cluster, so a refused name leaves nothing behind there (#303).
- `ccluster register` keeps the infra-plane context's `tls-server-name` in the credentials
  Secret (`config.tlsClientConfig.serverName`), so Argo CD and the operator check the API
  server's certificate against the same name kubectl does.
- `ccluster get componentset` shows component health messages, falling back to sync
  messages, and components still being removed.
- Both CLIs check that the saved control plane serves the ccluster API before using it,
  and report a one-line error when it does not: in the Go CLI `ccluster register`,
  `unregister`, `list`, `get` and `server`, and in `ccluster-py` `ccluster register` and
  `unregister`, as `ccluster init` already did. Every command now says the control plane
  "does not serve the ccluster API"; `init` used to name `CCLInfraPlane`.
- `ccluster-py` shows a one-line error with the cause when it cannot connect to the
  Kubernetes API server.

### Security
- The operator and compute-ssh images and the `ccluster` CLI release tarballs are built
  with Go 1.27.4, picking up its `net/http` fix for an HTTP/1 server crash.
- `go.mod` requires `github.com/klauspost/compress` v1.20.5, past the zstd decoder panic in
  CVE-2026-116591. No binary built from this repository linked the affected code; the
  upgrade clears dependency scanners that read `go.sum`.

## [0.1.0] - 2026-11-13

### Added
- `CCLComponentSet` reports `status.componentHealthStatuses`: each released component's
  `health` (`Healthy`, `Progressing`, `Degraded`, `Suspended`, `Missing`, `Unknown`,
  `Succeeded` or `Failed`), `reason`, `message` and `lastTransitionTime`, as its chart's
  health function judges it from Argo CD's resource tree, read through argocd-server.
  `job_deployment`, `dynamo_deployment` and `compute_deployment` judge their Job,
  DynamoGraphDeployment and load balancer; every other chart starts from Argo CD's
  aggregate health and adds its Pods, such as one in CrashLoopBackOff or waiting for a GPU.
  The reasons the operator sets itself are Go constants, `ComponentHealthReason<Reason>`,
  in the API package; a chart's own reasons are exported from its chart package, such as
  `jobdeployment.ReasonComplete`.
- `status.componentSyncStatuses` keeps an entry for a component removed from the spec until
  its Application is gone, with `removal` set to `DeletePending` or `Deleting`.
  `status.componentHealthStatuses` lists it too, judged by the default health function.
  `Progressing` reports the reason `ComponentRemoving` while those Applications are deleted.
- The cp operator takes `--componentset-max-concurrent-reconciles` (default 4), the number
  of `CCLComponentSet`s it reconciles at once, for the rollout and for component health
  each. Before, it reconciled them one at a time.
  `CCLInfraPlane`s are still reconciled one at a time.
- `catalogs/cluster_base/kai_scheduler` installs the KAI scheduler (upstream chart
  v0.15.3), which every `deployments` chart names as its `schedulerName` by default and
  whose `Queue` CRD `kai_gpu_queues` needs. Install it before both. It bin-packs GPUs,
  sets requests and limits for the scheduler, binder and operator, and creates an
  unlimited `default-queue` for pods without a `kai.scheduler/queue` label. The admission
  webhook does not set the `nvidia` RuntimeClass on GPU pods, because the catalog runs
  gpu-operator with its container toolkit off, and a node's containerd may then have no
  `nvidia` runtime handler. A checksum ConfigMap resyncs the Application when values
  that reach the hook-applied `kai-config` Config CR change. `cluster_base.Components()`
  installs it after gpu-operator.
- `catalogs/cluster_base/istio` takes `istio-cni.tolerations` (`IstioCNI.Tolerations`), which
  replaces the istio-cni-node DaemonSet's tolerations; an empty list removes them all. Unset,
  the DaemonSet keeps the upstream wildcard tolerations.
- The ip operator verifies `metrics_server`: `Verified` stays False until the
  `v1beta1.metrics.k8s.io` APIService is Available, which HorizontalPodAutoscalers and
  KEDA's cpu and memory triggers need. The check accepts any metrics server, so a managed
  cluster's built-in one passes and the chart should be left out there. The ip
  operator's ClusterRole now reads APIServices.
- The ip operator verifies `kube_prometheus_stack`: `Verified` stays False until the
  Service `prometheus/prometheus-op-kube-prometh-prometheus`, the address the inference
  and dynamo ScaledObjects and prometheus-adapter hardcode, has a ready endpoint. A
  Prometheus under another name or namespace fails. The ip operator's ClusterRole now
  reads EndpointSlices.
- `ccluster list infraplanes|componentsets -n NS` and
  `ccluster get infraplane|componentset NAME -n NS` show what is registered and deployed in
  a namespace, as a table, a summary, or with `-o yaml|json` the objects. `list -A` lists
  across every namespace.
- `Client.ListInfraPlanes` and `Client.ListComponentSets` in Go, and
  `CCLClient.list_infraplanes` and `CCLClient.list_component_sets` in Python, list one
  namespace.
- `ccluster server` serves a read-only dashboard of the control plane saved by
  `ccluster init` at `http://127.0.0.1:8484` and opens it in the browser, naming the
  control plane by its kubeconfig context. It counts the available infra planes and the
  finished component sets, and tables both kinds: planes with their conditions, and sets
  by status (finished, rolling out, failed, terminating) with their components in
  rollout order by health, followed by any removed component whose chart is still
  being uninstalled. It refreshes every five seconds and keeps the last data with a
  notice when a refresh fails. Without `-n` it reads across the cluster and
  offers every namespace holding either kind; without cluster-wide read access it says
  so and suggests `-n`. With `-n` it reads only that namespace. It reads with the
  kubeconfig context's credentials, listens only on 127.0.0.1, ::1 or localhost, and
  answers only requests addressed to one of those names. The UI is built with React and
  NVIDIA's Kaizen UI design system in the style of NVIDIA's platform UI, with a light/dark toggle
  that starts from the system setting, and is embedded in the binary, so the release
  tarballs and `go install` include it.

### Changed
- **Breaking:** `catalogs/cluster_base/istio` upgrades Istio from 1.24.6 to 1.32.0, which
  supports Kubernetes 1.33 to 1.37. The chart pulls its subcharts from
  `https://blob.istio.io/istio-release/charts`, because Istio stopped publishing to
  `istio-release.storage.googleapis.com` at 1.31. Sidecars are now injected as native
  sidecars, the Istio default since 1.27, so `istio-proxy` runs as an init container. Istio
  does not support an in-place upgrade across this many minor versions.
- **Breaking:** `cluster_base/final_stack` renames its Let's Encrypt HTTP-01 ClusterIssuer
  from `letsencrypt-prod` to `acme-ca`, the issuer the Ingresses of `inference_deployment`
  and `dynamo_deployment` request. On a plane built from `cluster_base` they now get a
  trusted certificate instead of nginx's fake one. Its ACME account key Secret is now
  `acme-ca-account-key`, so the issuer registers a new account, under the email
  `ccluster-dev@nvidia.com`. Anything else that requested `letsencrypt-prod` must request
  `acme-ca`. Issuance needs a publicly resolvable domain and port 80 on the ingress
  LoadBalancer reachable from the internet.
- **Breaking:** `cluster_base/istio` defaults `istio-cni` to the standard CNI paths,
  `cniConfDir: /etc/cni/net.d` and `cniBinDir: /opt/cni/bin`, which suit EKS, kind and
  kubeadm. The previous k3s defaults left `istio-cni-node` unready, and the component
  Degraded, on every other cluster. On k3s set `cniConfDir` to
  `/var/lib/rancher/k3s/agent/etc/cni/net.d` and `cniBinDir` to
  `/var/lib/rancher/k3s/data/cni` (`istio.CNIConfDirK3s`, `istio.CNIBinDirK3s`); on GKE
  COS set `cniBinDir` to `/home/kubernetes/bin` (`istio.CNIBinDirGKE`).
- **Breaking:** `status.componentSyncs` is renamed `status.componentSyncStatuses` and loses
  `health`; health is in `status.componentHealthStatuses`.
- A component is released only once the one before it is `Healthy` or `Succeeded` as its
  chart judges it, not as Argo CD's aggregate health says. A running `job_deployment` Job
  now lets the next component follow, and a crash-looping Pod or a pending
  DynamoGraphDeployment holds it. When the resource tree cannot be read, the aggregate
  decides, as before.
- Updates follow list order, like the first rollout: a component's new spec is written only
  once every component before it has synced its own current spec and is `Healthy` or
  `Succeeded`. An edit that changes several components reaches them one at a time, and a
  component that does not finish holds back updates to every component after it.
- The Application of a component removed from the spec is deleted only after every
  remaining component has finished, one at a time, highest `ccluster.nvidia.com/wave` label
  first. Before, it was deleted in the same pass that wrote the new spec. `Progressing`
  stays `True` until the last one is gone.
- Deleting a `CCLComponentSet` while removals still wait deletes the removed components'
  Applications first, then the remaining components' in reverse order.
- The rollout judges component health in spec order and stops at the first component that
  is not finished, so a pass reads no resource tree past it. All the reads of one pass share
  one 10-second deadline.
- The cp operator no longer reconciles a `CCLComponentSet` when Argo CD's periodic refresh
  of one of its Applications changes nothing but the refresh time. Before, every refresh
  made the rollout and the component health controller judge the set again. A rollout pass
  that could not read a component's resource tree now tries again after 30 seconds, which
  the next refresh used to do.
- The cp operator skips the `CCLComponentSet` status write when the status is unchanged,
  such as after an Application event that changes nothing the status reports. This saves
  one API request per such reconcile.
- `ccluster-cp-operator` reads each of its own flags from a `CCLUSTER_*`
  environment variable named after it, such as `CCLUSTER_BASE_DOMAIN` for `--base-domain`,
  with a flag on the command line taking precedence. The `ccluster-cp` chart sets them in
  `manager.envOverrides`, a map, so an install sets the base domain with
  `--set manager.envOverrides.CCLUSTER_BASE_DOMAIN=<domain>` without restating the
  chart's other settings, and a release keeps its own pinned catalog revision.
  `manager.args` now holds only `--leader-elect`.
- `ccluster register`, in Go and Python, waits until the control plane has reached the
  registered cluster, the CCLInfraPlane's `ClusterConfigApplied` condition being `True`, and
  prints the cluster's domain. If that takes over two minutes it fails with the condition's
  reason and message, such as `ClusterUnreachable` for a `--server` the control plane cannot
  reach, instead of reporting success. The quickstart's `register.py` and Go `register`
  wait for `ClusterConfigApplied` rather than `Available`.
- `ccluster-py` catalog `Values` models keep keys they do not model, at any depth, and
  `catalogs.entry` and `catalogs.component` pass them to the chart unchanged, as the
  operator already does. A chart value outside the Go type, such as
  `ingress-nginx.controller.podLabels`, no longer needs a separate side channel; a
  misspelled key is no longer rejected. The generated schemas no longer set
  `additionalProperties: false`. The CRD models are unchanged.

### Removed
- **Breaking:** `cluster_base` no longer installs external-dns on infra planes. The
  `external_dns` component and its Go and Python values packages are removed. Ingress
  hosts already resolve through the wildcard records the control plane publishes for each
  plane. An existing plane keeps its external-dns until its `cluster_base` CCLComponentSet
  is reapplied without it, when the cp operator prunes the Application. Records it wrote
  stay in the zone until deleted by hand.
- **Breaking:** `cluster_base` no longer installs SPIRE. The `spire` and `spire_crds`
  components and their Go and Python values packages are removed, with final_stack's
  ClusterSPIFFEIDs and SPIRE OIDC discovery Ingress and the unused spiffe-helper
  ConfigMaps in `cert_manager`, `fluent_bit` and `kube_prometheus_stack`. `final_stack`
  now holds only the ClusterIssuer and no longer reads `global.cluster.domain`. An
  existing plane keeps SPIRE until its `cluster_base` CCLComponentSet is reapplied.
- **Breaking:** `cluster_base` no longer installs the OpenTelemetry Collector. The
  `opentelemetry_collector` component and its Go and Python values packages are removed;
  nothing in the catalog sent telemetry to it. An existing plane keeps it until its
  `cluster_base` CCLComponentSet is reapplied.
- **Breaking:** `compute_deployment` drops `domain` and `deploymentUrl`, and its SSH
  Service loses its `external-dns.alpha.kubernetes.io/hostname` annotation. A compute
  deployment is reached by its LoadBalancer address until #221 gives it a DNS name.
- **Breaking:** `spirecrds.Verify` and `catalogs/common` are removed. The ip operator's
  ClusterRole no longer reads CustomResourceDefinitions.
- **Breaking:** `catalogs/cluster_base/istio` drops `ciliumIstioPatch`. Enabled, it rendered
  a second, partial `istio-cni-node` DaemonSet in `kube-system`, which the API server rejects,
  so the Application could not sync and the real DaemonSet in the component's namespace kept
  its wildcard tolerations. On Cilium, set `istio-cni.tolerations` without the wildcards, so
  that istio-cni-node waits for cilium-agent.
- **Breaking:** `namespace_base` no longer creates the `ecr-image-pull` Secret or labels
  the namespace `ecr-anywhere.centml.ai/namespace: enabled`, and the workload charts no
  longer list `ecr-image-pull` in `imagePullSecrets`. A pod now lists only the Secret
  `imagePullSecret` creates and the `imagePullSecretNames`, and has no `imagePullSecrets`
  when both are unset. Private images are pulled through those values or through
  credentials the cluster's nodes already have. This already shipped in 0.0.9, whose notes
  left it out.

### Fixed
- `cluster_base/gpu_operator` now creates the ResourceQuota `gpu-operator-critical-pods` in
  its namespace, covering the `system-node-critical` and `system-cluster-critical` priority
  classes. On GKE, which admits pods of those classes outside `kube-system` only in a
  namespace with such a quota, gpu-operator and node-feature-discovery pods were rejected and
  the component never became Healthy. The new `quota.criticalPodLimit` value sets the quota's
  pod limit, 2048 by default.
- Component health counts a Pod that crash-loops in an init container, such as
  `istio-validation` or a native sidecar like `istio-proxy`, as `Degraded`, and explains it
  with that container's last exit, such as `OOMKilled`. Argo CD judges a running Pod by its
  app containers alone, so such a Pod stayed `Progressing` without a reason.
- `cclclient.NewForConfig` returns an error, and Python's `CCLClient` raises `ValueError`,
  for an empty namespace, which the Kubernetes clients read as every namespace.

## [0.0.9] - 2026-11-05

### Added
- A Go build of the `ccluster` command line, released as
  `ccluster_X.Y.Z_<os>_<arch>.tar.gz` for Linux and macOS on amd64 and arm64 and
  installable with `go install github.com/NVIDIA/ccluster/cmd/ccluster@vX.Y.Z`. It has the
  Python command's `init`, `register` and `unregister`, their long flags and the same
  config file; it does not accept the short forms `-cp` and `-ip`. The Python command stays
  in `ccluster-py`; install one or the other, since both are called `ccluster`.
  `ccluster completion bash|zsh|fish` prints a shell completion script; the README shows
  how to load it.
- `github.com/NVIDIA/ccluster/pkg/cclclient`, a Go client designed like the Python
  `CCLClient`: it registers and unregisters infra planes and applies, polls and deletes
  component sets in one namespace. `ComponentSetFinished` checks a set already in hand,
  such as one from an informer, for convergence. `catalogs.Component` places the entry a
  chart package's `New` returns onto an infra plane.
- A generated Go client for the API in `github.com/NVIDIA/ccluster/pkg/client`: a typed
  clientset with server-side apply and a fake that tracks field ownership, apply
  configurations with `Extract` functions, listers and a shared informer factory for
  `CCLInfraPlane`, `CCLComponentSet` and `CCLClusterConfig`.
- The API's Go package exports the condition types and reasons the operators report,
  such as `CCLComponentSetConditionProgressing` and `CCLComponentSetReasonWaveSyncFailed`,
  so Go code can match conditions without repeating their strings.
- `CCLInfraPlane` gains `status.domain`, the domain the cp operator derives for the plane,
  written on every status update whether or not the cluster is reachable, and a `Domain`
  column. `CCLClusterConfig` gains `status.domain`: the `spec.domain` the ip operator last
  verified the cluster against, from the same pass as `observedGeneration`.
- The cp operator writes the `CCLClusterConfig` singleton into each infra-plane cluster,
  carrying the plane's derived domain, using the plane's credentials Secret (the one Argo
  CD uses). A new `ClusterConfigApplied` condition reports `Applied`, `CRDMissing`,
  `Conflict`, `AccessDenied`, `ClusterUnreachable`, `UnsupportedCredentials` or
  `InvalidCredentials`, and `Unknown/NotAvailable` while `Available` is `False`. A plane
  writes and deletes only the `CCLClusterConfig` it created: any other, such as one applied
  by hand, is left alone and reported as `Conflict`, retried every minute, until it is
  deleted. Deleting the `CCLInfraPlane` deletes the `CCLClusterConfig` it created. A plane
  registering the cp cluster itself is written with the operator's own ServiceAccount,
  which the cp role now grants `cclclusterconfigs`. New cp flag `--infraplane-resync-period`
  (default 5m) sets how often a written `CCLClusterConfig` is rewritten to restore drift.
- The cp operator watches each infra-plane cluster's `CCLClusterConfig` and copies its
  status, verbatim, into the new `CCLInfraPlane.status.clusterConfig`, so the ip operator's
  `Verified` condition is visible on the control plane; `kubectl get cclinfraplane` shows it
  in a `Verified` column. A change on the infra plane, including a deleted
  `CCLClusterConfig`, reconciles the `CCLInfraPlane` at once, and
  `--infraplane-resync-period` is a safety net. A `ccluster_remote_watches` metric counts
  the infra-plane clusters being watched.
- The ip operator reports the cluster's LoadBalancers in a new
  `CCLClusterConfig.status.loadBalancers`: every Service of type `LoadBalancer` labelled
  `ccluster.nvidia.com/loadbalancer: <lb>`, listed by name with its `ip` and `hostname`.
  It watches those Services, so a newly assigned address shows at once. Two Services with
  the same name are left out and reported as `Verified=False/LoadBalancerConflict`. The cp
  operator copies the list into `CCLInfraPlane.status.clusterConfig`. The label's value is
  the chart's choice and becomes the plane's subdomain, `*.<lb>.<domain>`, so it has to be
  a DNS label and unique on the cluster. The ip operator's ClusterRole gains read access to
  Services.
- The cp operator writes an external-dns `DNSEndpoint` per `CCLInfraPlane` into its own
  namespace (or `--dns-endpoint-namespace`), pointing `*.<lb>.<domain>` at each of the
  plane's LoadBalancers labelled `ccluster.nvidia.com/loadbalancer: <lb>`, such as
  `*.nginx.<domain>` at its ingress: an A or AAAA record for an IPv4 or IPv6 address, in
  canonical form and with an IPv4-mapped IPv6 address as IPv4, a CNAME for a hostname. A
  LoadBalancer without an address has no record, and the DNSEndpoint is withdrawn while
  none has one and when the plane is deleted. The records go into the most specific DNS
  zone external-dns manages that the domain falls under, which the user creates and
  delegates. A new `DNSReady` condition and `DNS` column report on it,
  `DNSEndpointCRDMissing` while external-dns is not installed, `InvalidLoadBalancer` for a
  LoadBalancer that gets no record because its label value cannot be a DNS label or its
  address is not valid, such as an IP with a zone or a hostname that is not a lowercase DNS
  name, and `DNSEndpointError` when the DNSEndpoint cannot be written. The operator's
  ClusterRole gains `externaldns.k8s.io` `dnsendpoints`.
- The cp chart gains an optional external-dns dependency (`external-dns.enabled`, off by
  default) that publishes those DNSEndpoints and nothing else: it reads only the release
  namespace and only the `crd` source. Its provider, zones and credentials are set through
  its values. `make deploy-cp DNS=true` enables it.
- The cp chart declares `ccluster-cp`, a read-only Argo CD account (`apiKey` only,
  `applications, get` on every Application), for the operator to read Applications'
  resource trees, live manifests and events from argocd-server. When the chart installs
  Argo CD, a post-install hook creates the account's token and stores it in Secret
  `ccluster-cp-argocd-token`; with an existing Argo CD, the user creates it. The cp
  operator reads argocd-server's API through its Service in the Argo CD namespace, which
  must be in the operator's cluster. New flags `--argocd-server-service` (default
  `argocd-server`) and `--argocd-token-secret` name the Service and the token Secret; the
  cp chart's default arguments set the Service for the bundled Argo CD.
- `inference_deployment`, `compute_deployment`, `job_deployment` and `dynamo_deployment`
  take `imagePullSecretNames` and `secretEnvVars`, which name Secrets in the release
  namespace. Secret values no longer have to pass through the CCLComponentSet or the Argo
  CD Application, and a pull Secret kept current by another tool is used on the next pull.
  `imagePullSecretNames` are added to every pod's `imagePullSecrets` after the chart's
  own, each once. Each `secretEnvVars` entry, `{secretName, key}`, is set after `envVars`
  as a `secretKeyRef`. The charts never create or read these Secrets. With both values
  unset, the rendered objects are unchanged. In `dynamo_deployment`, `secretEnvVars` is
  filtered as `envVars` is: `DYN_ROUTER_MODE` sets the Frontend's router mode, and
  `DYN_EVENT_PLANE`, `DYN_REQUEST_PLANE`, `PYTHONHASHSEED`, `DYN_SELF_HOST_METADATA`,
  `DYN_ROUTER_QUEUE_THRESHOLD`, `DYN_DISABLE_FRONTEND_ADMIN_API`,
  `DYN_DISABLE_FRONTEND_NVEXT` and `DYN_VLLM_ENABLE_INFERENCE_V1_GENERATE` are dropped.
  `Validate` rejects a `secretEnvVars` variable that is also in `envVars` or that the
  chart can set itself, and `HF_TOKEN` set by both `hfToken` and `secretEnvVars`.
- Python: `CCLClient.check_infraplane` dry-runs the CCLInfraPlane `apply_infraplane`
  writes, so the API server checks it without anything being written.
- Every merge to `main` publishes `ccluster-py` to PyPI as a pre-release of the next
  version, `X.Y.Z.dev<N>` with `N` the commit count, next to the `X.Y.Z-dev.<sha>` charts
  of the same commit, so a development chart has a matching client. `pip` installs it only
  when pinned exactly, given `--pre`, or no release satisfies the requested range.

### Changed
- **Breaking:** The cp operator requires `--base-domain` and refuses to start without a
  valid one. Each CCLInfraPlane's domain is derived as `<name>.<namespace>.<base-domain>`.
  The cp operator writes that domain to the plane's `CCLClusterConfig` and publishes
  `*.<lb>.<name>.<namespace>.<base-domain>` for each labelled LoadBalancer. Two planes can
  never claim equal or overlapping domains (#159), and one DNS zone for the base domain
  covers every plane. Changing the base domain moves every plane's domain, records and
  SPIFFE trust domain, so set it once per control plane. Add `--base-domain` to the cp
  chart's `manager.args`. `make deploy-cp` and `make run-cp` pass `BASE_DOMAIN`, which
  defaults to `example.com`.
- **Breaking:** A CCLInfraPlane's name must be a DNS label of at most 63 characters, since
  the domain is derived from it.
- **Breaking:** A `CCLClusterConfig` applied by hand to a cluster a `CCLInfraPlane`
  registers makes that plane report `Conflict`. Delete it so the cp operator writes its
  own.
- **Breaking:** `catalogs/cluster_base/ingress_nginx` now creates the controller Service,
  as a `LoadBalancer` labelled `ccluster.nvidia.com/loadbalancer: nginx`, where it used to
  create none. An infra plane gets a new cloud load balancer on its next sync; a Service
  provisioned for the controller outside ccluster is no longer needed.
- **Breaking:** The `final_stack` SPIRE OIDC discovery Ingress moves from
  `oidc-discovery.<domain>` to `oidc-discovery.nginx.<domain>`, under the ingress's
  wildcard record. The old URL stops resolving to it, so anything configured with it, such
  as an AWS IAM OIDC provider for SPIRE JWTs, must be updated to the new URL.
- **Breaking:** The `inference_deployment` and `dynamo_deployment` Ingress host moves from
  `<name>.<namespace>.<domain>` to `<name>.nginx.<domain>`, under the ingress's wildcard
  record; `domain` is now the plane's domain. The namespace is no longer part of the host,
  so two deployments with the same name on one plane claim the same host.
- **Breaking:** The API's Go package moves from `github.com/NVIDIA/ccluster/api/v1alpha1`
  to `github.com/NVIDIA/ccluster/api/ccluster/v1alpha1`, the group/version layout the
  Kubernetes code generators expect. Go code that imports it changes its import path; the
  CRDs and their `apiVersion` are unchanged.
- **Breaking:** `SchemeBuilder` in `api/ccluster/v1alpha1` is now an apimachinery
  `runtime.SchemeBuilder` rather than controller-runtime's deprecated `scheme.Builder`, so
  the API package no longer imports controller-runtime. `AddToScheme` is unchanged.
- **Breaking:** The Python `CCLClient`, and so the Python `ccluster` command, applies
  under the field manager `ccluster` instead of `ccluster-py`, the same as the Go client
  and command, so either can update or shrink what the other applied.
- **Breaking:** The generated Python models reuse identical classes (`datamodel-codegen
  --reuse-model`). In `ccluster.v1alpha1.cclinfraplane`, `Condition` is now the type of
  `status.clusterConfig.conditions`, and `status.conditions` takes `Condition1`, a subclass
  of it. A `CCLInfraPlaneStatus` built from `Condition` instances fails validation; build it
  from `Condition1` instances or dicts. Reading conditions is unchanged.
- **Breaking:** The cp chart pins the bundled Argo CD's names with
  `argo-cd.fullnameOverride: ccluster-cp-argocd`, so its objects are named
  `ccluster-cp-argocd-*` whatever the release name. A release named `ccluster-cp` keeps
  its names. Upgrading a release with another name renames Argo CD's Deployments,
  StatefulSet, Services and ClusterRoles: Helm deletes the old objects and creates new
  ones, so Argo CD is briefly unavailable, and anything that refers to
  `<release>-argocd-server`, such as an Ingress, must be pointed at
  `ccluster-cp-argocd-server`. Secrets and `argocd-cm` keep their names.
- The operators, the API package and the generated Go client in
  `github.com/NVIDIA/ccluster/pkg/client` are built against Kubernetes v0.37.1 libraries
  and controller-runtime v0.25.2. The client's shared informer factory gains
  `StartWithContext`, `WaitForCacheSyncWithContext` and per-informer options.
- `go.mod` pins the Go toolchain, so CI, local `make` targets, the tools in `bin/` and the
  release images all build with the same Go version.
- The cp operator requeues a `CCLComponentSet` whose status write conflicts with a newer
  version, instead of returning the conflict as a reconcile error. These conflicts are
  routine, from a lagging cache or another writer, and no longer log `Reconciler error`
  with a stack trace or count toward `controller_runtime_reconcile_errors_total`.

### Removed
- **Breaking:** the typed `ingress_nginx` values drop `controller.service`, in Go
  (`ingressnginx.Controller.Service`) and in the generated Python models: the Service is
  fixed in the chart's values. Remove the field from any values that set it.

### Fixed
- `CCLComponentSet` rebuilds `status.componentSyncs` and the `Progressing` condition on a
  pass that fails validation or fails to apply. Before, such a pass advanced
  `status.observedGeneration` but kept the previous spec's report, so
  `comparedToMatchesSpec` could read `true`, and `Progressing` could read
  `RolloutComplete`, for a spec Argo CD had not compared. On a pass that fails validation,
  a component waiting for the operator is reported under the `Validated` reason, such as
  `InfraPlaneNotFound`.
- `CCLComponentSet` status leaves out an Application whose back-reference names another
  `CCLComponentSet`. Before, `status.componentSyncs` could report that Application's health
  and sync as one of its own components.
- `inference_deployment`, `compute_deployment` and `job_deployment` pods schedule when
  `nodeAffinityLabels` is unset or empty. The charts rendered a required node affinity
  whose only `nodeSelectorTerms` entry had no expressions, which Kubernetes matches to no
  node, so the pod stayed `Pending`. Without labels the charts now render no node affinity,
  as `dynamo_deployment` already did; with labels the output is unchanged.
- The Python `ccluster register` has the control plane check the CCLInfraPlane, its name
  included, before creating the cluster-admin ServiceAccount, binding and token on the
  infra-plane cluster, so a refused name leaves nothing behind there (#165).

### Security
- The operator and compute-ssh images are built with Go 1.27.3 and golang.org/x/net
  v0.60.0, picking up the fixes in https://go.dev/cl/847187 and the `crypto/x509`
  security fixes in Go 1.27.3.

## [0.0.8] - 2026-10-21

### Changed
- The operator and `compute-ssh` images are built on NVIDIA's distroless base,
  `nvcr.io/nvidia/distroless/static:v4.1.4`, instead of upstream
  `gcr.io/distroless/static:nonroot`. They still run as UID 65532.
  Their OCI labels describe ccluster rather than the base image:
  `org.opencontainers.image.revision` is the commit the image was built from, and
  `version` and `created` are empty, because a release retags rather than rebuilds.
- The `final_stack` `letsencrypt-prod` ClusterIssuer no longer sets an ACME account
  email, so clusters no longer register their Let's Encrypt account under a fixed
  third-party address.

## [0.0.7] - 2026-10-21

### Added
- `ccluster-py` installs a `ccluster` command built on click. `ccluster init -cp CONTEXT`
  saves the control plane's kubeconfig context after checking it serves the ccluster API.
  `ccluster register NAME -n NS -ip CONTEXT [--server URL]` then creates a cluster-admin
  ServiceAccount token on the infra-plane cluster and registers it with that control plane as
  the CCLInfraPlane NAME.
  `ccluster unregister NAME -n NS` deletes the CCLInfraPlane and its credentials Secret,
  leaving the infra plane's ServiceAccount and token in place.
- The compute-ssh launcher that `compute_deployment` copies into the user container is
  built from `catalogs/deployments/compute_deployment/compute-ssh` and published as
  `ghcr.io/nvidia/ccluster-compute-ssh`, tagged with the commit hash on every merge to
  main and with `X.Y.Z` on release.
- `inference_deployment`, `compute_deployment`, `job_deployment` and `dynamo_deployment`
  take `podLabels` and `podAnnotations`, added verbatim to every pod the chart creates,
  including the Dynamo Frontend and workers. A key the chart sets itself keeps the chart's
  value. They are for the caller's own metadata and must never carry tenant input, which
  belongs in `userAnnotations`. Rendered output is unchanged when they are unset.
- `spire_crds` has the first real check, `spirecrds.Verify`: it checks that the three SPIRE CRDs are
  Established, through the new `common.CRDsEstablished` helper in the `catalogs/common`
  package, which holds helpers shared by catalog chart packages. The ip operator can now
  read CustomResourceDefinitions.

### Changed
- **Breaking:** the cp operator's `--argocd-namespace` defaults to the operator's own
  namespace, where the cp chart installs Argo CD, instead of `argocd`. A plain
  `helm install` of the chart with its bundled Argo CD now works in any namespace. With an
  existing Argo CD in another namespace, set `--argocd-namespace` in `manager.args`, or
  `ARGOCD_NAMESPACE` for `make deploy-cp`.
- `compute_deployment`'s `sshInjectorImage` is optional and defaults to
  `ghcr.io/nvidia/ccluster-compute-ssh` at the release version. A caller that sets it
  keeps its own image; the image must provide `/compute-ssh`.

### Fixed
- The `istio` cluster_base component now reaches `Synced`, so the components after it in a
  CCLComponentSet are released. The cp operator tells Argo CD to ignore, and not revert,
  the `failurePolicy` that istiod sets on its two validating webhooks once it is serving.
- `job_deployment` no longer sets the `Replace=true` sync option on its Job. An automated
  sync that followed the one creating the Job tried to replace it, which Kubernetes always
  rejects for an existing Job, so the Application's sync stayed failed and the
  CCLComponentSet stopped at `WaveSyncFailed` after the Job had succeeded.

## [0.0.6] - 2026-10-12

### Added
- `CCLComponentSet` status gains `componentSyncs`, which reports Argo CD's health and sync
  verdict for each released component and whether that verdict was reached on the spec the
  operator wrote.
- The first ccluster-ip-operator controller: it runs every `catalogs/cluster_base`
  component's `Verifier` against the `CCLClusterConfig` and reports the outcome as its
  `Verified` condition, naming each failing chart with the error its Verifier returned.
  Each `cluster_base` chart is registered in the operator's verifier registry
  (`internal/controller/ip`) with a check its chart package defines; every chart starts
  with one that always passes, and real checks follow. The ip ClusterRole is now generated from `internal/controller/ip`.
- `dynamo_deployment` gains `kvTransfer`, which selects the NIXL backend of the
  disaggregated pools, UCX or LIBFABRIC. LIBFABRIC requires `kvTransfer.efa`, which gives
  every worker one EFA device through DRA.
- `dynamo_deployment` and `inference_deployment` gain `volumeMounts`. Dynamo mounts the
  claims into the Frontend and every worker.

### Changed
- `inference_deployment` renders `hpa.cooldownPeriod: 0` as 1800, as the platform chart
  does.
- `inference_deployment` sidecars emit only inbound `downstream_rq` stats.
- The Applications the operator writes carry their Helm values as `source.helm.values`, a
  YAML document, instead of `source.helm.valuesObject`. Argo CD renders the two
  identically. Existing Applications are rewritten on the next reconcile; Argo CD compares
  the rewritten source, which renders the same manifests, so the rewrite alone starts no
  sync.

### Removed
- **Breaking:** `supplementalGroupIds` is removed from the `compute_deployment`,
  `inference_deployment` and `job_deployment` values. It added the host GIDs that AMD GPU
  device nodes need, and no supported accelerator uses it. `inference_deployment` now
  renders no pod `securityContext`. With the list empty it rendered
  `securityContext: null`, which server-side apply rejects, so Argo CD never created the
  Rollout.
- **Breaking:** `compute_deployment` drops `sshUsername`, `sshPassword` and
  `sshGithubUsername`, and the Secret that held the password. `sshPublicKey` is now
  required and is the only way to log in, as it already was for every compute deployment
  the platform creates.

### Fixed
- A CCLComponentSet no longer releases the next component on a `Healthy`/`Synced` verdict
  left over from the previous spec: it waits until Argo CD's `status.sync.comparedTo`
  names the spec the operator wrote and no operation, including a PostSync hook, is
  pending or running. A failed sync of that spec, including a failed hook, is reported as
  `WaveSyncFailed`.
- The `inference_deployment` KEDA query counts only the deployment's own pods. It summed
  the in-flight requests of every inference deployment in the namespace on the same port.
- `dynamo_deployment` and `inference_deployment` render an `hpa.averageValue` outside
  1-2^53 as 2^53 instead of passing it to KEDA.
- `job_deployment` no longer sets `ttlSecondsAfterFinished: 7200` on its Job. After the
  TTL controller deleted a finished Job, self-heal created it again and it ran again. The
  finished Job now stays until the CCLComponentSet is deleted; its pods stay unless pod
  garbage collection deletes them first.

## [0.0.5] - 2026-10-05

### Added
- `CCLClusterConfig`, a cluster-scoped singleton describing the infra-plane cluster the
  ip operator runs in (its domain). The ip chart ships this CRD; the cp chart does not.
- Release artifacts carry their license payload. The operator images ship `LICENSE`,
  `THIRD_PARTY_NOTICES.md` and the license and NOTICE files of every linked Go module
  under `/licenses`; the packaged Helm charts include `LICENSE` and
  `THIRD_PARTY_NOTICES.md`; the `ccluster-py` wheel and sdist include `LICENSE`.
  `THIRD_PARTY_NOTICES.md` now also lists the Go module licenses and the argo-cd chart
  the cp chart bundles.

### Removed
- **Breaking:** The `cluster_base/teleport_kube_agent` component, its Go package and its
  `ccluster.catalogs.cluster_base.teleport_kube_agent` Python model. It wrapped the
  AGPL-3.0 upstream chart, the catalog's only non-permissive dependency, and needed a
  caller-run Teleport cluster; deploy the upstream chart directly instead.
  `cluster_base.Components` no longer includes it.

## [0.0.4] - 2026-09-30

### Added
- `CCLClient.is_component_set_finished(*, name)` reports whether a set is applied and
  reported converged, with one read. It requires successful validation and Application
  writes, completion conditions for the current generation, and a ComponentSet that is
  not being deleted.
- `CCLClient.get_component_set(*, name)` and `CCLClient.get_infraplane(*, name)` read one
  object and return it as its model, raising `NotFoundError` if it does not exist.
- `component_set_current_conditions(component_set)` returns the conditions the operator
  computed from the object's current generation, keyed by type, so a caller can read the
  reason and message behind a rollout that has not finished.
- The operator and catalog `Chart.yaml` files carry `home`, `sources` and `maintainers`,
  and every `cluster_base` chart has a description. `THIRD_PARTY_NOTICES.md` records
  teleport-kube-agent as AGPL-3.0, fetched from upstream by Argo CD rather than
  redistributed.

### Changed
- **Breaking:** `CCLClient(namespace, api_client=None)` becomes
  `CCLClient(namespace, *, api_client)`. `api_client` is required and there is no
  in-cluster default, so the caller decides which connection its clients share. Clients
  built on the same `api_client` reuse its API discovery results, so a client per
  namespace costs nothing more.
- **Breaking:** Constructing a `CCLClient` reads and writes no object: it no longer
  creates its namespace. `CCLClient.ensure_namespace()` does, and is the only method that
  does, so a mistyped namespace fails against the API server rather than quietly gaining a
  working infra plane.
- **Breaking:** `CCLClient.create_infraplane` and `CCLClient.create_component_set` are
  renamed `apply_infraplane` and `apply_component_set`. Both server-side apply, so they
  create the object or update it in place; the old names said only the first.
- **Breaking:** `CCLClient` methods take the object's name by keyword only, for example
  `delete_component_set(name="local-base")`.

### Fixed
- Application and AppProject reconciliation no longer deletes the Argo CD status and any
  pending operation on the objects it manages: the managed spec is replaced with a patch
  instead of a whole-object update. Explicit null Helm values survive a spec rewrite.
- A CCLComponentSet waits for a referenced CCLInfraPlane whose status is still the
  previous generation's, rather than trusting an `Available` condition computed for an
  older spec. The status reports that separately from a plane that is not Available.
- A write to an Application or AppProject built on a stale read is retried in place
  instead of failing the reconcile. Neither object has a status subresource, so Argo CD's
  own status writes move the resource version the operator's patch carries, and a read
  from the informer cache can miss an object that already exists. Neither lost race
  surfaces as a transient `ApplicationFailed` condition on the CCLComponentSet any more.
- Pyright and Pylance no longer report `apiVersion` as a missing argument when a
  `CCLInfraPlane` or `CCLComponentSet` is constructed: `CustomResource.api_version` passes
  its default to `Field` by keyword, the only form type checkers read as a default.

## [0.0.3] - 2026-09-16

### Added
- `catalogs/deployments/`, `catalogs/resources/` and `catalogs/namespace_base/`: the
  tenant charts ported from the legacy Python catalog, one version of each and without
  the cserve variants. `inference_deployment` (from `inference_deployment_v3`),
  `compute_deployment`, `job_deployment` and `dynamo_deployment` are the workloads;
  `kai_gpu_queues` and `persistent_volume` are the GPU quota queues and tenant volumes
  they reference through `kaiQueue` and `volumeMounts`; `namespace_base` is the
  namespace baseline they assume. Each pairs a Helm chart with a Go package (`Values`,
  `Validate`, `New`) and generated Pydantic models under `ccluster.catalogs`. The charts
  take camelCase values, scope everything to the release namespace instead of a user id,
  and read plain values in place of the base64 fields the Argo CD `--set` path needed.
- `catalogs/components`: the registry of every chart in the catalog. Adding a chart is
  now a directory with a `component.go`, one line in `components.go` and
  `make python-generate`; a test fails when the list and the tree disagree.
- `CCLClient.create_component_set(name, components)` and
  `CCLClient.delete_component_set(name)` in `ccluster-py`. `create_component_set`
  server-side applies a `CCLComponentSet` in the client's namespace from a list of
  `ComponentSpec`s built with `ccluster.catalogs.component`, so calling it again updates
  the set in place; `delete_component_set` returns as soon as the delete is accepted and
  leaves the operator to uninstall the set's charts in reverse, one at a time.
  `python/examples/create_component_set.py` drives both from the command line.

### Changed
- `CCLClient.register_cluster` and `unregister_cluster` are renamed
  `create_infraplane` and `delete_infraplane`, after the `CCLInfraPlane` they create and
  remove and matching `create_component_set` and `delete_component_set`.
  `python/examples/register_cluster.py` is now `create_infraplane.py`.
- `ccluster-py` models a CRD's `spec` and `status` only: `CCLInfraPlaneSpec`,
  `CCLInfraPlaneStatus`, `CCLComponentSetSpec`, `CCLComponentSetStatus` and their nested
  types, in `ccluster.v1alpha1.<kind>`, generated straight from the CRD schema by
  `hack/pyschema` and datamodel-code-generator, constraints and docstrings included.
  `ccluster.v1alpha1.base` is a hand-written generic `CustomResource[Spec, Status]`
  template with a small `ObjectMeta`; `ccluster.v1alpha1` itself is generated from the
  CRD kinds with the `Kind` enum and one concrete `CustomResource` per kind
  (`CCLComponentSet`, `CCLInfraPlane`), which `CCLClient.create_infraplane` and
  `create_component_set` build and return. `hack/pyschema` now reflects chart `Values`
  only and shapes no Python; the chart packages are written by the generator with
  `CHART` appended, and the catalog and version directories are namespace packages.

## [0.0.2] - 2026-09-11

### Added
- `ccluster.client.CCLClient` in `ccluster-py`: `register_cluster(name, server=None,
  bearer_token=None, ca_cert=None)` creates an Argo CD-shaped credentials Secret and the
  `CCLInfraPlane` that points at it, and `unregister_cluster(name)` removes both. The
  client writes into one namespace, creating it if needed, and connects with the
  in-cluster configuration unless given an `ApiClient`. With no `server`, `bearer_token`
  or `ca_cert`, `register_cluster` registers the cluster the operator itself runs in,
  credential-free, using Argo CD's special-cased in-cluster server address.
  `python/examples/register_cluster.py` drives it from the command line. `ccluster-py`
  now depends on the `kubernetes` package.

### Changed
- Charts published from `main` are versioned `X.Y.Z-dev.<sha>`, where `X.Y.Z` is the
  `VERSION` file with the patch bumped (`0.0.2-dev.<sha>` after `v0.0.1`), instead of
  `0.0.0-g<sha>`. Dev builds now sort between the release they follow and the next one.
- `make build-installer-*` (and so `make build` / `make helm-generate`) no longer rewrites
  `config/{cp,ip}/kustomization.yaml`. The overlays commit the image name
  `ghcr.io/nvidia/ccluster-{cp,ip}-operator` and set no tag; the deployed image is
  `manager.image` in the chart's `values.yaml`, stamped at `make helm-package`, so the
  kustomize image was dead output that only dirtied a tracked file.
- The chart values toggles follow the plugin's new naming: `crd.enabled`,
  `metrics.enabled`, `certManager.enabled`, `prometheus.enabled`, `rbac.helpers.enabled`
  (was `rbacHelpers.enable`) and, for consistency, `argo-cd.enabled`. New keys with the
  plugin's defaults: `manager.enabled`, `manager.terminationGracePeriodSeconds`,
  `metrics.secure`, `rbac.namespaced`, `serviceAccount.*`, `networkPolicy.enabled`. The
  unused `manager.env` and `manager.envOverrides` keys are gone. The rendered manifests are
  otherwise unchanged, except that an empty `manager.image.tag` now falls back to
  `Chart.appVersion`.

### Fixed
- `manager.imagePullSecrets` in the `ccluster-cp` and `ccluster-ip` charts is now rendered
  into the manager Deployment's pod spec. It was declared in `values.yaml` but no template
  consumed it, so a chart installed from a cluster that needs credentials for the private
  `ghcr.io/nvidia` images went `ImagePullBackOff` with the value silently ignored. The
  charts are regenerated with kubebuilder v4.15.0, whose `helm/v2-alpha` plugin emits the
  block; the Makefile now pins and downloads that version instead of using whatever is on
  `PATH`.

## [0.0.1] - 2026-09-04

First release. Everything below is new; the entries that described intermediate states
of the unreleased tree (the `CCLDeployment` to `CCLComponentSet` rename, the move from
kustomize to Helm deploy targets, and fixes to code that never shipped) are folded into
the description of what ships.

### Added
- `CCLInfraPlane` (`ccluster.nvidia.com/v1alpha1`), which registers an infra-plane cluster
  with Argo CD. The control-plane operator creates one Argo CD `AppProject` per namespace,
  restricted to the catalog repository, and mirrors the Secret named by
  `spec.clusterCredentialsRef` into the Argo CD namespace as a project-scoped cluster
  Secret named `<namespace>-<name>`. The project is removed by the last CCLInfraPlane in
  the namespace.
- `CCLComponentSet` (`ccluster.nvidia.com/v1alpha1`), which rolls out an ordered bundle of
  catalog charts onto registered clusters. Each component becomes one Argo CD
  `Application` in the CCLComponentSet's own namespace under that namespace's project; a
  component's Application is not created until every component before it reports Healthy
  and Synced, and teardown runs in reverse, one at a time. Progress is reported on
  `status.conditions` as `Validated`, `ComponentsApplied` and `Progressing`. The
  controller starts and reports `ApplicationCRDMissing` when Argo CD is not installed,
  and picks up the Application watch on restart once it is.
- `catalogs/cluster_base`, a pure-Helm catalog of 18 platform components (Istio,
  cert-manager, SPIRE, KEDA, GPU Operator, kube-prometheus-stack, Longhorn, external-dns,
  Fluent Bit, Argo Rollouts and more), which is what `CCLComponentSet` component `chart`
  paths resolve against. The repository and revision are operator configuration
  (`--catalog-repo-url`, `--catalog-revision`), settable at deploy time with
  `make deploy-cp CATALOG_REPO_URL=... CATALOG_REVISION=...`.
- Go packages describing each `catalogs/cluster_base` chart's Helm values as typed structs,
  under `github.com/NVIDIA/ccluster/catalogs/...`. Each exports
  `New(namespace, values) (v1alpha1.ComponentEntry, error)`, building the API type
  directly; `catalogs/cluster_base.Components(infraPlane)` returns a sample set of all
  eighteen in rollout order to copy and edit. `teleport_kube_agent` validates its required
  values rather than installing an agent that cannot connect. These are a convenience for
  Go callers, not a validation layer: the CRD's `values` field remains untyped.
- `ccluster-py`, a generated Pydantic v2 rendering of the CRDs and of every catalog
  component's values, published to PyPI. Regenerated by `make python-generate`; CI fails
  on drift from the Go types.
- Helm charts `ccluster-cp` and `ccluster-ip` for the two operators, generated from the
  kustomize overlays by the kubebuilder `helm/v2-alpha` plugin and published to
  `oci://ghcr.io/nvidia/charts`. `make deploy-cp` / `deploy-ip` install them with
  `helm upgrade --install`; `make undeploy-*` uninstalls but keeps the CRDs
  (`helm.sh/resource-policy: keep`), so custom resources survive.
- Argo CD as a pinned dependency of the control-plane chart, installed alongside the
  operator by `make deploy-cp` and never by the operator itself. Skip it with
  `make deploy-cp ARGOCD=false`; bump it with `make helm-deps-update-cp`. The bundled
  application controller runs with `controller.diff.server.side` to match the
  `ServerSideApply` sync option on every generated Application, so charts with very large
  CRDs converge instead of reporting OutOfSync forever.
- `make helm-adopt-crds-cp`, which hands CRDs applied by `make install` over to the Helm
  release without deleting anything.
- Release pipeline. Every merge to `main` publishes both operator images (`:<sha>`) and
  both charts (`0.0.0-g<sha>`) to GHCR. A release is a reviewed PR titled
  `release: new ccluster version vX.Y.Z` that updates this file and the root `VERSION`
  file, followed by a GitHub Release on its merge commit, which retags the images as
  `X.Y.Z`, re-packages the charts, publishes `ccluster-py==X.Y.Z` to PyPI and attaches
  the assets. The workflow refuses a tag that disagrees with `VERSION`, and PRs carrying
  the `release` label run the full e2e tier in CI.
- Agent skills under `.agents/skills/` (`commit-pr`, `release`, `pr-review`) that write
  down the commit, release and review procedures for any coding agent; `.claude/skills`
  symlinks to the same directory.
- Two-tier end-to-end suite. `make test-e2e` deploys with `ARGOCD=false` into a
  disposable kind cluster and covers RBAC, watch wiring and the status paths reachable
  without Argo CD; `make test-e2e-full` upgrades the same release to real Argo CD and
  proves ordered release, reverse teardown, `selfHeal` drift correction, a values change
  rolling forward, and the AppProject as a tenancy boundary.
- `DESIGN.md`, describing the control-plane design and the alternatives rejected along
  the way, notably Argo CD `ApplicationSet` generators and the `RollingSync` strategy.
- Legacy `catalog` package: Helm charts paired with typed Pydantic value schemas for the
  cluster base components and the workload charts `inference_deployment_v3`,
  `cserve_deployment_v3`, `compute_deployment`, `job_deployment` and `namespace_base`.
  Being retired in favour of `catalogs/` and `ccluster-py`.
- Community-health files (Code of Conduct, Contributing, Security, Support, Maintainers).

<!--
Template for future releases:

## [X.Y.Z] - YYYY-MM-DD
### Added
### Changed
### Deprecated
### Removed
### Fixed
### Security
-->

[0.1.1]: https://github.com/NVIDIA/ccluster/compare/v0.1.0...v0.1.1
[0.1.0]: https://github.com/NVIDIA/ccluster/compare/v0.0.9...v0.1.0
[0.0.9]: https://github.com/NVIDIA/ccluster/compare/v0.0.8...v0.0.9
[0.0.8]: https://github.com/NVIDIA/ccluster/compare/v0.0.7...v0.0.8
[0.0.7]: https://github.com/NVIDIA/ccluster/compare/v0.0.6...v0.0.7
[0.0.6]: https://github.com/NVIDIA/ccluster/compare/v0.0.5...v0.0.6
[0.0.5]: https://github.com/NVIDIA/ccluster/compare/v0.0.4...v0.0.5
[0.0.4]: https://github.com/NVIDIA/ccluster/compare/v0.0.3...v0.0.4
[0.0.3]: https://github.com/NVIDIA/ccluster/compare/v0.0.2...v0.0.3
[0.0.2]: https://github.com/NVIDIA/ccluster/compare/v0.0.1...v0.0.2
[0.0.1]: https://github.com/NVIDIA/ccluster/releases/tag/v0.0.1
