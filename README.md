<p align="center">
  <img src="web/public/logo.svg" alt="Loco" width="180">
</p>

<p align="center">
  <strong>Deploy to every region. Trace every request. Own every server.</strong>
</p>

<p align="center">
  <a href="https://loco.build/">Website</a> ·
  <a href="https://docs.loco.build/">Docs</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#deploy-with-a-coding-agent">Coding agents</a> ·
  <a href="#self-hosting">Self-hosting</a>
</p>

Loco is an open-source application platform you can host on your own Kubernetes clusters. Deploy from a local directory, a [GitHub repository](https://docs.loco.build/deployment/loco-yaml/#deploy-from-github) or a public container image. Loco handles builds, HTTPS and rollouts across regions.

When checkout slows down after a deploy, the dashboard shows which regions are running the new version. Trace a request through your services and roll back if you need to.

<p align="center">
  <a href="https://staging.loco.build/media/loco-tour-v3.mp4">
    <img src="web/public/media/loco-tour-v3.jpg" width="720" alt="Loco dashboard comparing a storefront's services and jobs in production and staging">
    <br>
    Watch the storefront demo (1:08)
  </a>
</p>

## Quick start

Use your team's Loco instance or [run one locally](#contributing). If your workspace has several environments, set `LOCO_ENV` to the one you want to deploy to.

1. [Install the CLI](https://docs.loco.build/getting-started/install/) on macOS or Linux. Replace the example URLs with your instance's API and dashboard URLs.

   ```sh
   curl -fsSL https://loco.build/install.sh | sh
   loco login --host https://api.example.com --web-host https://app.example.com
   ```

2. From an app directory without a `loco.yaml`, deploy a web service. Replace `8080` with your app's port.

   ```sh
   loco deploy --name web --port 8080 --wait
   ```

   Review the plan and confirm. Loco builds from your `Dockerfile` or uses [Railpack](https://railpack.com/) if you don't have one. The CLI prints the public URL and follows the rollout until the app is ready.

3. Open the URL, check the deployment and follow the logs.

   ```sh
   loco resource status web
   loco logs web --follow
   ```

## Deploy with a coding agent

After signing in, open your app's repository in your coding agent and paste this prompt.

```text
Read https://loco.build/skills.md and deploy this app to my current Loco instance.
Check which port the app listens on and show me the plan before deploying.
After I confirm, check the rollout and give me the public URL.
```

Agents can also read the [documentation index](https://docs.loco.build/llms.txt) or the [full docs](https://docs.loco.build/llms-full.txt) as Markdown.

## Run a private API in two regions

To run a storefront's API close to its callers, put this `loco.yaml` in the API's source directory. Replace the example regions with codes from `loco region list`.

```yaml
version: 1
partial: storefront
services:
  api:
    port: 8080
    regions:
      us-ca-1: { cpu: 250m, memory: 512Mi, replicas: { min: 2, max: 2 } }
      us-va-1: { cpu: 250m, memory: 512Mi, replicas: { min: 1, max: 1 } }
```

Preview the changes, then deploy to both regions.

```sh
loco infra plan
loco deploy --wait
```

In this example, Loco builds one image and runs two replicas in California and one in Virginia. The API stays private because the file omits `domains`. In both regions, the storefront can call `http://api` to reach the replicas in its own environment and cluster.

The same [`loco.yaml`](https://docs.loco.build/deployment/loco-yaml/) can define background workers, scheduled jobs and separate settings for staging and production.

## Trace a slow checkout

Open **Metrics** in the dashboard and compare response times by region. Select a spike and choose **View logs** to see what happened in that region at that time. For a closer look, use the CLI.

| What to check | Command |
| --- | --- |
| Which services are using the most CPU or memory? | `loco metrics` |
| What errors did the web service log? | `loco logs web --query 'level:error'` |
| Which part of a request took the longest? | `loco trace list`, then `loco trace get <trace-id>` |
| Which version was running before the slowdown? | `loco deployment list web` |

To [roll back](https://docs.loco.build/operations/applications/), run `loco deployment rollback <id> --wait` with the earlier deployment's ID. Loco restores its image, settings and variables in the regions where it ran.

## Self-hosting

Loco's control plane runs the platform API and dashboard. You can put it on the same Kubernetes cluster as your apps or connect worker clusters in multiple regions. Each region's gateway routes traffic directly to your apps. If the control plane goes offline, running apps keep serving requests while new deployments wait.

Check the [cluster requirements](https://docs.loco.build/operations/self-hosting/), then follow the [installation guide](https://docs.loco.build/reference/installation/). The operator CLI, `locoadm`, generates a Git repository that Flux uses to install Loco. See the [example repository](examples/gitops/) and [architecture guide](https://docs.loco.build/reference/architecture/).

## Contributing

Install [mise](https://mise.jdx.dev/getting-started.html) and Docker or OrbStack. Clone this repository and start Loco from its root directory.

```sh
mise run setup
mise run dev
```

Run `mise run stack` to find the local URLs. See [local development](https://docs.loco.build/contributing/development/) for sign-in instructions and [AGENTS.md](AGENTS.md) for the repository layout and contribution guidelines.

Loco is available under the [MIT License](LICENSE).
