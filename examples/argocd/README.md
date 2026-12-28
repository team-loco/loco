# Loco through Argo CD

These files install a control plane and a worker on one cluster with [Argo CD](https://argo-cd.readthedocs.io). Follow the [installation guide](https://docs.loco.build/reference/installation#install-through-argo-cd).

`root.yaml` is the Application you apply. It creates the Applications in `apps/`, one per chart. `apps/repository.yaml` tells Argo CD where the charts are.
