### Added
- `CCLClient.apply_infraplane` and `apply_infraplane_with_credentials_version` in
  `ccluster-py` accept an optional `server_name` (`TLSClientConfig.server_name`), written
  to the credentials Secret as `config.tlsClientConfig.serverName`.

### Fixed
- `ccluster register` in `ccluster-py` keeps the infra-plane context's `tls-server-name`
  in the credentials Secret, so Argo CD and the operator check the API server's
  certificate against the same name kubectl does.
