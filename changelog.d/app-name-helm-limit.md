### Changed
- **Breaking:** Each component name in a `CCLComponentSet` must be at most 25 characters.
  It is the Helm release name, which Helm caps at 53, and many charts start their object
  names with it, so a longer name could push a Service name past 63 characters and the
  component never synced. Recreate a `CCLComponentSet` that has a longer component name:
  the API server refuses changes to its components, and the Python SDK fails to read it
  or to list the sets in its namespace.
