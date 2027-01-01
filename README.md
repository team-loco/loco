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
- S3-compatible [buckets](https://docs.loco.build/operations/buckets/) for files, declared under `buckets:` in `loco.yaml`.
- Databases and other services that keep files on a [volume](https://docs.loco.build/operations/volumes/), declared under `volumes:` in `loco.yaml`.

https://github.com/user-attachments/assets/52a08258-84e0-461f-8307-90045b831271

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

[team-loco/loco-examples](https://github.com/team-loco/loco-examples) holds complete applications with several services, jobs and a bucket, each deployed with one `loco.yaml`.

Run `loco help` to see all available commands or `loco help deploy` for deployment options. Open the [Loco dashboard](https://loco.build/) or run `loco web` to inspect deployments, logs, metrics and traces.

## Deploy with a coding agent

Open your application's repository in your coding agent and paste this prompt.

```text
Deploy my app to Loco: https://loco.build/skills.md
```

The agent follows the [deployment guide](https://loco.build/skills.md) to install the CLI, help you sign in and deploy your app. It checks the rollout and reports the public URL if your app has one.

## Contributing

Install [mise](https://mise.jdx.dev/getting-started.html) and Docker. Clone this repository and start Loco from its root directory.

```sh
mise run setup
mise run dev
```

Run `mise run stack` to find the local URLs. See [local development](https://docs.loco.build/contributing/development/) for sign-in instructions and [AGENTS.md](AGENTS.md) for the repository layout and contribution guidelines.

Loco is available under the [MIT License](LICENSE).
