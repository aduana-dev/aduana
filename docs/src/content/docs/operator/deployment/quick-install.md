---
title: Quick install
description: Try aduana on your own machine with one command, in two microVMs that leave the host untouched.
sidebar:
  order: -1
---

One script sets up aduana and a cluster for it to deploy to, each in its own [microsandbox](https://microsandbox.dev/) microVM. Nothing is installed on your machine, and one command removes it all.

:::caution
This is for trying aduana out. The sign-in passwords are public, and nothing is backed up. For a real install, see [Install with Helm](/docs/operator/deployment/helm/).
:::

## Before you start

- **microsandbox**, tested with 0.8.7. It runs on macOS with Apple silicon, and on Linux with KVM.

  ```sh
  curl -fsSL https://install.microsandbox.dev | sh
  ```

- **`curl` and `bash`**.
- **Memory.** Each microVM can use up to 4 GB. After an install they use about 2.5 GB together.
- **Free ports** 9080, 9556, 9123 and 443 on `127.0.0.1`. You can pick others.

## Install

```sh
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- --version 0.12.1
```

`--version` is the release to install, 0.12.0 or later. Without it you get the latest one. The script pulls the published chart and images and builds nothing. It takes a few minutes, mostly downloads.

To read the script first, open [quick-install.sh](https://docs.aduana.dev/quick-install.sh).

## What you get

| MicroVM | What runs in it |
| --- | --- |
| `aduana-platform` | aduana, PostgreSQL, ClickHouse, and Dex for sign-in |
| `aduana-apps` | Envoy Gateway, cert-manager and the aduana agent, already connected as the cluster `quick-install` |

Both run k3s. Everything is reachable from your machine, and only from it:

| Address | What it is |
| --- | --- |
| `http://localhost:9080` | aduana. Sign in as `admin` / `admin` for the Admin role, or `user` / `user` for the User role. |
| `https://<name>.apps.127-0-0-1.sslip.io` | Your apps. |
| `http://dex.127-0-0-1.sslip.io:9556/dex` | The sign-in page. aduana sends you there. |
| `http://127.0.0.1:9123` | ClickHouse. |

`sslip.io` is a public DNS service. Any name ending in `127-0-0-1.sslip.io` resolves to `127.0.0.1`, so each app gets an address without any DNS setup. The certificate is self-signed, so your browser asks you to accept it. With `curl`, use `-k`.

## Deploy something

Follow [Getting started](/docs/user-guide/getting-started/), and give the app an address under `apps.127-0-0-1.sslip.io`. Two of aduana's defaults stop many public images:

- **The security gate** refuses images with high or critical vulnerabilities that have not been ignored. To try such an image anyway, open the app, choose **Vulnerabilities** and change its **Security gate**. See [Security](/docs/user-guide/security/#the-security-gate).
- **Containers can't run as root.** Use an image that sets another user, such as `nginxinc/nginx-unprivileged:alpine` on port 8080.

## Look around the clusters

Both microVMs have `kubectl` and [k9s](https://k9scli.io/):

```sh
msb exec -t aduana-platform -- k9s
msb exec -t aduana-apps -- k9s
```

## Options

```sh
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- --version 0.12.1 --ui-port 9090
```

| Option | Default | What it sets |
| --- | --- | --- |
| `--version` | The latest release | The aduana release |
| `--registry` | `ghcr.io/aduana-dev` | Where the chart and images are published |
| `--ui-port` | 9080 | Port for aduana |
| `--dex-port` | 9556 | Port for the sign-in page |
| `--clickhouse-port` | 9123 | Port for ClickHouse |
| `--gateway-port` | 443, or 8443 | Port for your apps |
| `--cpus` | 4 | CPUs of each microVM |
| `--memory` | 4G | Memory limit of each microVM |

The script uses 8443 for your apps when 443 is taken, and on Linux when your user can't open ports below 1024. aduana's links to apps carry no port, so add `:8443` to them yourself.

## Stop, start and remove

```sh
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- stop
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- start
curl -fsSL https://docs.aduana.dev/quick-install.sh | bash -s -- uninstall
```

`stop` keeps your data. After a reboot, run `start`. `uninstall` deletes both microVMs and everything in them.

There is no upgrade command. To try another release, uninstall and install again.

## Limits

microsandbox's Linux kernel is smaller than a normal one. That leaves these gaps, which a real cluster doesn't have:

- **No request metrics or traces.** They come from an eBPF program that attaches to kernel and app functions, and microsandbox builds its kernel without the support for that: kprobes, uprobes, tracing and BTF. No setting turns them on. Logs, and each app's CPU and memory, do work. The cluster's settings show the telemetry pod as not ready for this reason, with an error about `/sys/kernel/tracing`.
- **No load balancing between instances for calls inside the cluster.** One instance gets all the calls from other apps. Requests to an app's public address are spread normally.

## If it doesn't work

- **`port … is in use`**: pick another port with the options above.
- **`the microVM aduana-platform already exists`**: run `start` to use it, or `uninstall` to begin again.
- **An `sslip.io` address doesn't resolve**: some routers and DNS filters drop public names that point at `127.0.0.1`. Use another DNS server, or add the name to `/etc/hosts`.
- **A scan fails with `The scan ended without a result`**: agents before 0.16.1, which aduana 0.12.0 installs, do this on a cluster's first scan. Open the app, choose **Vulnerabilities** and click **Scan now**.
- **Anything else**: look inside the microVMs.

  ```sh
  msb exec aduana-platform -- kubectl get pods -A
  msb exec aduana-apps -- kubectl get pods -A
  msb exec aduana-apps -- kubectl -n aduana-system logs deploy/aduana-agent
  ```

The microVMs trust the certificate authorities your machine trusts, so downloads work behind a company proxy that inspects TLS. Pods inside them don't, so scans can fail there.
