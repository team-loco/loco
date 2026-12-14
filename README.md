<p align="center">
  <img src="web/public/logo.svg" alt="Loco" width="180">
</p>

<p align="center">
  <strong>The next generation of infrastructure.</strong>
</p>

<p align="center">
  <a href="https://loco.build/">Website</a> ·
  <a href="https://docs.loco.build/">Docs</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#deploy-with-a-coding-agent">Coding agents</a> ·
  <a href="https://docs.loco.build/operations/self-hosting/">Self-hosting</a>
</p>

Loco is an open-source application platform built on Kubernetes. Deploy your applications from a local directory, a [GitHub repository](https://docs.loco.build/deployment/loco-yaml/#deploy-from-github) or a public container image. Loco handles builds, HTTPS and rollouts across regions.

- Applications written in almost any language, built with [Railpack](https://railpack.com/) or your own `Dockerfile`.
- Websites, APIs and other HTTP services with automatic HTTPS.
- Private services that communicate over HTTP, gRPC or TCP.
- Background workers that process queues or consume events.
- Cron jobs that run on a schedule and one-off jobs you start on demand.

<p align="center">
  <a href="https://staging.loco.build/media/loco-tour-v3.mp4">
    <img src="web/public/media/loco-tour-v3.jpg" width="720" alt="Loco dashboard comparing a storefront's services and jobs in production and staging">
    <br>
    Watch the storefront demo (1:08)
  </a>
</p>

## Quick start

[Install the CLI](https://docs.loco.build/getting-started/install/) on macOS or Linux and sign in to Loco.

```sh
curl -fsSL https://loco.build/install.sh | sh
loco login
```

For a web app without a [`loco.yaml`](https://docs.loco.build/deployment/loco-yaml/), run this from the app's directory. Replace `8080` with the port your app listens on.

```sh
loco deploy --name web --port 8080 --wait
```

Review the plan and confirm. Loco builds your app, prints its public URL and waits for it to start serving traffic. Open the URL and follow the logs with `loco logs web --follow`.

## Deploy with a coding agent

Open your application's repository in your coding agent and paste this prompt.

```text
Deploy my app to Loco: https://loco.build/skills.md
```

The agent follows the [deployment guide](https://loco.build/skills.md) to install the CLI, help you sign in and deploy your app. It checks the rollout and reports the public URL if your app has one.

## Run a private API in two regions

To run a storefront's API close to its callers, put this [`loco.yaml`](https://docs.loco.build/deployment/loco-yaml/) in the API's source directory. Replace the example regions with codes from `loco region list`.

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

In this example, Loco builds one image and runs two replicas in California and one in Virginia. The API stays private because the file omits `domains`. In each region, the storefront calls `http://api` to reach the API in the same environment and cluster.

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

## Contributing

Install [mise](https://mise.jdx.dev/getting-started.html) and Docker. Clone this repository and start Loco from its root directory.

```sh
mise run setup
mise run dev
```

Run `mise run stack` to find the local URLs. See [local development](https://docs.loco.build/contributing/development/) for sign-in instructions and [AGENTS.md](AGENTS.md) for the repository layout and contribution guidelines.

Loco is available under the [MIT License](LICENSE).
