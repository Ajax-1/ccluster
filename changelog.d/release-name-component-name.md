### Changed
- **Breaking:** The cp operator releases each chart under its component's name instead of
  the Application's, `<set>-<component>`. Charts name their objects after the release, so
  a set name such as `c12345-cluster-base` made `dynamo_platform`'s webhook Service name
  longer than the 63 characters Kubernetes allows, and the component never synced. A
  plane already installed from `cluster_base` does not upgrade in place: the first
  component, `kube_prometheus_stack`, puts the release in its operator Deployment's
  selector, which cannot change, so Argo CD reports a comparison error and never syncs
  it, and the components after it wait. Reinstall such planes.
