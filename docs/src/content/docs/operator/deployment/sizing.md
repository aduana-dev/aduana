---
title: Sizing
description: How many people one aduana backend serves at the same time, what limits it, and how to measure it on your own hardware.
sidebar:
  order: 7
---

One backend replica with one CPU core serves about **800 people using aduana at the same time**, while it manages 10 clusters and 3,000 apps. Past that the backend's core is used up, and **Observability** and Claude Code connections get slow first.

That number comes from a benchmark in the repository, measured once on a laptop that was also doing other work. Treat it as a starting point and [measure your own](#measure-your-own-hardware) before you rely on it.

The benchmark runs with aduana's own telemetry off, which is the default. Pushing traces of every request costs the backend some of its core: with many people, keep a share of the traces instead. See [How much is traced](/docs/operator/deployment/monitoring/#how-much-is-traced).

## What to give aduana

| For | Give |
| --- | --- |
| The backend's CPU | 1 core for every 800 people at the same time. The fleet takes little: 3,000 apps cost 0.06 cores with almost nobody signed in |
| The backend's memory | The chart's 1 GiB limit is plenty. It stayed under 250 MiB |
| PostgreSQL | 2 cores. At 800 people it used 0.9 cores on average and 1.4 at the peaks, and stayed under 400 MiB |

The chart requests a tenth of a core for the backend and sets no CPU limit (`backend.resources`), so on a busy node the backend can get much less than one core. Raise the request to what the table says.

"At the same time" means with the web app open. A person who closed the tab costs nothing. An install with 2,000 accounts rarely has more than a few hundred people on it at once.

More backend CPU, or more replicas (`backend.replicaCount`), add capacity, since [any replica serves any request](/docs/operator/architecture/components/#running-several-replicas). The benchmark runs one replica with one core, so it doesn't say how much each addition gives.

## What was measured

| | |
| --- | --- |
| Version | 0.21.0, measured on 28 December 2026 |
| Backend | One replica of the release image, limited to 1 CPU core and 1 GiB of memory |
| PostgreSQL | Version 18 with its default settings, limited to 2 CPU cores and 2 GiB of memory |
| Fleet | 10 clusters, 60 projects, 120 environments and 3,000 apps, every app deployed and running 2 instances |
| Agents | One stand-in per cluster, speaking the real agent protocol. Each reports every app's CPU and memory every 15 seconds, as the agent does for apps under load |
| Machine | A laptop with 8 cores, running the containers in Docker Desktop and the simulated people beside them |

The people do what the web app does with a page open, on the web app's own timers:

| What they have open | Share | What that asks of the backend |
| --- | --- | --- |
| A canvas | 60% | A live event stream. The apps again every 15 seconds, and whenever an app's state changes. Deploy requests every 5 seconds |
| A canvas with an app's panel open | 20% | The same, plus the app's deployments every 3 seconds, and live logs for 20 seconds out of every 90 |
| **Observability** | 10% | Charts every 15 seconds and logs every 4. Each is a query sent to the cluster's agent |
| A canvas, while editing | 10% | The same as a canvas, plus a variable saved every minute, an app moved every 45 seconds, and a deploy every 10 minutes |

One person in ten also has [Claude Code connected](/docs/user-guide/connect-claude-code/), making five tool calls a minute.

Together that is about half a request a second for each person: 410 a second at 800 people.

## What counts as responsive

The benchmark adds people in steps. In each step they open the app at 10 a second, and the step is measured for two minutes once all of them are in. A step fails when any of these is broken:

- Any kind of read: 95% answered within 500 ms.
- Any kind of request: 99% answered within 2 seconds.
- At most 0.1% of requests fail. A request that takes 10 seconds counts as failed.
- A canvas hears of a status change within 2 seconds of the agent sending it.
- No agent loses its connection.

## Results

With one backend core and two PostgreSQL cores. CPU is in cores, averaged over the step. The two "slowest read" columns are the slowest kind of read of each sort: 95% of them were answered within that time.

| People | Requests a second | Failed requests | Slowest read, web app | Slowest read, Claude Code | Backend CPU | PostgreSQL CPU | Result |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |
| 400 | 203 | 0 | 135 ms | 40 ms | 0.38 | 0.42 | Passed |
| 800 | 408 | 0 | 282 ms | 359 ms | 0.77 | 0.93 | Passed |
| 900 | 460 | 3,340 | 1,887 ms | 1,159 ms | 0.93 | 1.15 | Failed |

## What gives out first

**The backend's CPU.** At 900 people the backend used 0.93 of its core, and all of it in two thirds of the readings. The requests that wait longest are **Observability**'s charts and logs, which go through an agent, and Claude Code's tool calls.

**The test setup gives out at about the same point.** The requests that failed at 900 people were, as far as the report shows, connections reset before they reached the backend. At 1,200 people nearly every request was reset while the backend sat idle. That is most likely the limit of Docker Desktop's port forwarding on the laptop, at about a thousand open connections, and not aduana's. So 800 is what this setup can show, and the backend's own limit on one core is close above it.

The database connections were never the limit. The backend held 8, and about one was busy on average.

**A rush used to be harder than a crowd.** An earlier version of the benchmark let 600 people open the app within 20 seconds. In 0.20.0 that kept one core busy for long enough that agents lost their connection to the backend 15 times, and reconnected by themselves. The backend stored each agent's status reports on the same path that answers the agent's keep-alive, so a slow report could end the connection. Since 0.21.1 it stores them apart, and the same rush drops no agent: 95% of every kind of read was answered within 130 ms.

## What changed after the first measurement

The first measurement gave 550 people, not 800. It showed two costs that could be avoided, and both are fixed in this version:

- **Finding a project read every app.** The projects list read every app in the installation, whichever projects the person could see, and every Claude Code tool call asked for it to find a project by name. With 3,000 apps that took 41 ms of database time a call, more than any other query. The list now reads only the projects the person can see, and a tool that only needs a name asks for names.
- **Every usage reading woke every canvas.** An app under load reports new CPU and memory readings every 15 seconds. Each one made every canvas on that cluster read its apps again, all at the same moment. Canvases are now told only when an app's state changes: its instances, phase, restarts or revision. They pick usage up on their 15-second timer.

The same 400 people now cost the backend 0.38 cores instead of 0.49, and PostgreSQL 0.42 instead of 0.56. Claude Code's slowest read went from 173 ms to 40 ms.

## What costs the most

These move the number more than anything else, so your own figure depends on them:

- **People with a page open.** Each one asks about half a request a second, and every request reads the person's session and permissions from the database.
- **Apps that report.** Every app's status is written again whenever its CPU or memory reading changes, which is every 15 seconds for an app under load.
- **Observability.** Each chart or log read is a round trip to the cluster's agent, so it costs the agent's time and the store's as well as the backend's.

## What this doesn't tell you

- **Builds, scans and base image updates.** The fleet's apps run images, and scanning is off.
- **ClickHouse.** The stand-in agents answer every telemetry query in 50 ms with no rows. A real store adds its own time to **Observability**.
- **More than one replica, or more than one backend core.**
- **A real network.** Everything ran on one machine.
- **The fleet's own limit.** The fleet was fixed at 10 clusters and 3,000 apps. A larger one leaves less room for people.
- **Sign-in.** People were already signed in. Your identity provider handles the sign-in rush at 9 in the morning.
- **More than about 800 people on one machine.** The test setup gets in the way there.
- **A quiet machine.** The laptop was busy with other work during the run, so a dedicated machine should give a little more.

## Measure your own hardware

```bash
make bench
```

This needs Docker, `go` and a checkout of the repository. It takes about 30 minutes, and it runs on its own throwaway backend and database: it never touches a running aduana.

It prints each step as it goes, and writes a report to `bench-results/` with the answer, every kind of request's timings, and what gave out first. The backend's log of the run is next to it.

Change the sizes to match what you plan to run:

```bash
BENCH_BACKEND_CPUS=2 BENCH_PG_CPUS=4 make bench
make bench BENCH_ARGS="--clusters 4 --projects 20 --environments 3 --apps 15"
```

Run it on a machine with cores to spare. The program that plays the people runs outside the limits, on the same machine. If it falls behind, the report says so, and that step tells you nothing about aduana.

[Testing](/docs/contributing/testing/#capacity-benchmark) describes how the benchmark works.
