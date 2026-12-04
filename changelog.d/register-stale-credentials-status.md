### Fixed
- **Breaking:** The Go and Python `ccluster register` commands now use `status.observedCredentialsResourceVersion` to confirm that the control plane evaluated the submitted credentials. Upgrade the control-plane operator and the CCLInfraPlane CRD before using the new CLI. Registration times out if either predates this field.
