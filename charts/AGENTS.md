# Chart Guidelines

Run mise commands from the repository root.

- Each chart change needs a helm-unittest test in the chart's `tests/` that fails before
  the change and passes after it. Assert the changed property; do not use `matchSnapshot`.
  See [TESTING.md](TESTING.md) for `mise run lint:charts`, `mise run test:charts` and the
  collector configuration tests that use pytest.
- Leave `version` in `Chart.yaml` at `0.0.0`. A release packages each chart at the Loco version,
  with its image digests and `releaseVersion` as the defaults in `values.yaml`.
- After changing `values.yaml` schema annotations, run `mise run chart:schema`.
  Do not edit generated `values.schema.json` files directly.
- `loco-worker` installs the Placement and Build CRDs from `templates/crds/`, which
  `mise run controller:gen` generates. Before installing a chart, run `mise run crds:apply` to
  apply the Gateway API and Envoy Gateway CRDs.
