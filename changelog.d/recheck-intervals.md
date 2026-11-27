### Added
- `ccluster-ip-operator` takes `--recheck-while-failing`
  (`$CCLUSTER_RECHECK_WHILE_FAILING`) and `--recheck-when-verified`
  (`$CCLUSTER_RECHECK_WHEN_VERIFIED`), exposed in the `ccluster-ip` chart's
  `manager.envOverrides`, to configure how often `cluster_base` Verifiers run (#94).

### Changed
- The ip operator's default re-verification intervals are now `30s` while failing and
  `1m` once verified (down from `1m` and `5m`).
