# controller

Kubernetes operator with an Placement reconciler and a Build reconciler. Select one with `--reconciler=placement|build`.

Generate CRDs, RBAC and deepcopy code: `mise run controller:gen`

Test: `mise run test:controller`
