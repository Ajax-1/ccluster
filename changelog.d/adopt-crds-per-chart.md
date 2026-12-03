### Added
- `make helm-adopt-crds-ip` hands CRDs installed by `make install` over to the ip Helm release, matching the existing `helm-adopt-crds-cp`.

### Fixed
- `make helm-adopt-crds-cp` adopted every unowned `*.ccluster.nvidia.com` CRD into the `ccluster-cp` release, so after `make install` it took `cclclusterconfigs` too, which only the ip chart ships. Each target now adopts only the CRDs its own chart ships.
