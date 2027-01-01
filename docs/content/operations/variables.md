---
title: "Variables and secrets"
---

A resource runs with **variables**: names and values such as `LOG_LEVEL=info` that its container sees as environment variables. Values that must stay hidden, such as an API key or a database password, are **secrets**. Variables belong to a resource in one environment. Secrets belong to an environment, and any resource in it can read one.

## Variables

Variables are plain configuration. Loco stores them as written for the resource in each environment, beside its image, command and args, records them with each deployment, and shows them to anyone who can read the resource. A deploy, a redeploy or rollback of a chosen deployment, a push deploy and a `loco.yaml` apply store the variables they ask for. A deploy with its own settings, a redeploy, a rollback and an apply store the port too. A region edit, a scale and a cancel leave them, so after a cancel the stored variables are those of the canceled deploy while the previous deployment runs. Set them in the `env` map of [loco.yaml](../deployment/loco-yaml.md#variables-and-secrets), in the **Variables** section of a resource's settings in the dashboard, or with `UpdateResource`'s `run`, which replaces the image, variables, command and args and checks `run_revision`. A resource a `loco.yaml` partial manages takes its variables only from the file. A save redeploys every region where the resource runs in the environment; where nothing runs, it only stores them and the next deploy runs them. A save that names no image leaves the stored one as it is. When that is a build that failed, was canceled or lost its image, each region keeps the image it runs, and a deploy without a `spec` is refused until a deploy or a save that names an image stores another one.

The value of a variable is at most 64 KiB, as written and with its [references](#references) to other resources replaced. The variables of a resource in one environment, together with the variables of other resources they refer to, total at most 256 KiB. The total counts each variable once: its name, its value as written, including the text of its references, and the values that replace those references. A reference to a secret is replaced by `${{ secrets.NAME }}` with single spaces, so a value close to 64 KiB that writes it as `${{secrets.NAME}}` can go over; [separate limits](../reference/api-environment.md) cover the values of secrets. A resource has at most 100 variables.

A save, a plan, a push deploy and a deploy with new or saved settings check these limits. A value over 64 KiB is refused with an error that names the variable, and a total over 256 KiB with one that names the resource's variables as a whole. A redeploy or rollback of a chosen deployment, a scale, a region edit, a restart and a cancel use the values a deployment recorded and check neither size. Making a variable larger can make the next deploy of another resource that refers to it fail.

## Secrets

A secret is a named value of one environment. Loco encrypts it before storing it, with the environment's data key, which the [secrets key provider](secrets-key-provider.md) wraps. No API returns a value: the dashboard and the CLI show a secret's name, its version, who set it last and the resources that use it.

Manage secrets on the **Secrets** page of the dashboard, which lists the secrets of the selected environment, or with the CLI:

```sh
loco secret set --env production STRIPE_API_KEY=sk_live_...
loco secret push --env production .env
loco secret list --env production
loco secret unset --env production STRIPE_API_KEY
```

Setting, importing and deleting secrets needs write access to the workspace; listing them needs read access. A resource reads a changed value on its next deploy or restart. A secret that the latest deployment of a resource reads cannot be deleted: the dashboard disables **Delete** and names those resources, and the API and `loco secret unset` refuse it. Remove the reference from their variables and deploy them first.

## References

A variable reads a secret by referring to it as `${{ secrets.NAME }}`:

```yaml
env:
  STRIPE_API_KEY: "${{ secrets.STRIPE_API_KEY }}"
  DATABASE_URL: "postgres://app:${{ secrets.DB_PASSWORD }}@db:5432/app"
```

A variable can also refer to an output of another resource in the workspace as `${{ resource.KEY }}`, where `resource` is the resource's slug. The slug `secrets` is reserved for references to secrets. Every resource provides these outputs, which the dashboard lists under **Connection variables** in its settings:

| Output | Value |
|---|---|
| `PRIVATE_HOST` | the resource's slug, such as `api` |
| `PORT` | the port saved for it in the environment; only a resource with a port provides it |
| `PRIVATE_URL` | `http://<slug>:<port>` with its saved port; only a resource with a port provides it |
| `PUBLIC_URL` | `https://` and its domain in the environment; only a resource with a domain provides it |

A [bucket](buckets.md#connect-to-a-bucket) provides `S3_ENDPOINT`, `S3_REGION`, `S3_BUCKET`, `S3_FORCE_PATH_STYLE`, `S3_ACCESS_KEY_ID` and `S3_SECRET_ACCESS_KEY` in place of these. `S3_SECRET_ACCESS_KEY` reaches the container as a secret, like a `${{ secrets.NAME }}` reference.

Any other key names one of that resource's variables, as saved for it in the environment, whether or not a deployment runs them. In the dashboard, **Add reference** picks a secret or an output, and each value shows what it resolves to, or why it does not resolve, as you type. There is no escape for `${{`: every `${{ … }}` in a value is a reference.

References resolve when a deployment is created. A variable whose resolved value contains a secret reaches the container through a Kubernetes Secret; the deployment record keeps the reference, never the value. A deployment is refused when a reference names a secret the environment does not have, a resource the workspace does not have, a key the resource does not provide, or when references form a cycle. Deploying a resource whose variables refer to another resource needs read access to that resource, not to the resources it refers to in turn. Deploying a resource whose variables read a secret needs read access to the workspace.
