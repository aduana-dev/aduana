---
title: Sizing
description: How many people one aduana backend serves at the same time, what limits it, and how to measure it on your own hardware.
sidebar:
  order: 7
---

One backend replica with one CPU core serves about **550 people using aduana at the same time**, while it manages 10 clusters and 3,000 apps. Past that, Claude Code connections get slow first, then the canvas. Nothing fails until well beyond it.

That number comes from a benchmark in the repository, measured on a laptop. Treat it as a starting point and [measure your own](#measure-your-own-hardware) before you rely on it.

## What to give aduana

| For | Give |
| --- | --- |
| The backend's CPU | 1 core for every 550 people at the same time. The fleet takes little: 3,000 apps cost 0.06 cores with almost nobody signed in |
| The backend's memory | The chart's 1 GiB limit is plenty. It stayed under 250 MiB |
| PostgreSQL | 2 cores. They carried 700 people, at 1.1 cores on average and 1.7 at the peaks. It stayed under 300 MiB |

The chart requests a tenth of a core for the backend and sets no CPU limit (`backend.resources`), so on a busy node the backend can get much less than one core. Raise the request to what the table says.

A second backend core alone raised the number from about 550 to 700, not to 1,100: by then the database's share of each request is what's slow. See [what gives out first](#what-gives-out-first).

"At the same time" means with the web app open. A person who closed the tab costs nothing. An install with 2,000 accounts rarely has more than a few hundred people on it at once.

More backend replicas (`backend.replicaCount`) add CPU too, since [any replica serves any request](/docs/operator/architecture/components/#running-several-replicas). The benchmark runs one replica, so it doesn't say how much each one adds.

## What was measured

| | |
| --- | --- |
| Version | The first commit after 0.20.0, on 28 December 2026 |
| Backend | One replica of the release image, limited to 1 CPU core and 1 GiB of memory |
| PostgreSQL | Version 18 with its default settings, limited to 2 CPU cores and 2 GiB of memory |
| Fleet | 10 clusters, 60 projects, 120 environments and 3,000 apps, every app deployed and running 2 instances |
| Agents | One stand-in per cluster, speaking the real agent protocol. Each reports every app's CPU and memory every 15 seconds, as the agent does for apps under load |
| Machine | A laptop with 8 cores, running the containers in Docker Desktop and the simulated people beside them |

The people do what the web app does with a page open, on the web app's own timers:

| What they have open | Share | What that asks of the backend |
| --- | --- | --- |
| A canvas | 60% | A live event stream. The apps again on every status change and every 15 seconds. Deploy requests every 5 seconds |
| A canvas with an app's panel open | 20% | The same, plus the app's deployments every 3 seconds, and live logs for 20 seconds out of every 90 |
| **Observability** | 10% | Charts every 15 seconds and logs every 4. Each is a query sent to the cluster's agent |
| A canvas, while editing | 10% | The same as a canvas, plus a variable saved every minute, an app moved every 45 seconds, and a deploy every 10 minutes |

One person in ten also has [Claude Code connected](/docs/user-guide/connect-claude-code/), making five tool calls a minute.

Together that is about 0.56 requests a second for each person: 310 a second at 550 people.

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
| 400 | 224 | 0 | 173 ms | 173 ms | 0.49 | 0.56 | Passed |
| 600 | 338 | 0 | 326 ms | 396 ms | 0.70 | 0.91 | Passed |
| 650 | 367 | 0 | 396 ms | 614 ms | 0.76 | 0.98 | Failed |
| 700 | 395 | 0 | 416 ms | 506 ms | 0.79 | 1.22 | Failed |
| 800 | 453 | 1,059 | 908 ms | 1,001 ms | 0.90 | 1.33 | Failed |

A second run of the same gave 550 passed and 600 failed, with Claude Code's slowest read at 506 ms. The two runs are within 10% of each other, and the lower one is the number at the top of this page.

With two backend cores and the same PostgreSQL, 700 people passed: the web app's slowest read took 359 ms and Claude Code's 310 ms, with the backend at 0.82 of its two cores. 750 failed, again on Claude Code, at 531 ms.

## What gives out first

**Claude Code's tool calls.** In every run, they were the first requests over 500 ms, while every read the web app makes was still under 440 ms and no request had failed.

A tool finds a project by its name, and that lookup reads every app in the installation, whichever projects the person may see. With 3,000 apps it takes 41 ms of database time when nothing else is going on. At 600 people it ran five times a second and took more database time than any other query: four times the next one. When a burst of other requests arrives, tool calls wait behind it. That is also why a second backend core helped less than it might: the wait had moved to PostgreSQL, which peaked at 1.9 of its 2 cores.

**Then the backend's CPU, in bursts.** At 650 people the backend used 0.76 of its core on average, but all of it in a fifth of the readings. The bursts come from status changes. When an agent reports, every canvas open on that cluster reads its apps again at the same moment. With 650 people on 10 clusters, that is about 60 requests arriving together every 15 seconds for each cluster. On one core they queue, and 95% of those reads took up to 396 ms.

**At 800 people** the backend's one core was used up: at its limit in about 60% of the readings. Canvases heard of status changes up to 2.7 seconds late, and their reads took up to 908 ms. Between 0.3% and 2% of requests failed, depending on the run.

Don't read much into what failed at 800. With two backend cores, 800 people were answered quickly, yet 57 of 54,000 requests were still cut off, all as reset connections. That is most likely the test setup's own limit, at about a thousand open connections through Docker Desktop, and not aduana's.

**A rush is harder than a crowd.** An earlier version of the benchmark let 600 people open the app within 20 seconds. That kept one core busy for long enough that agents lost their connection to the backend 15 times. They reconnected by themselves. With people arriving at 10 a second, no agent dropped at any size.

The database connections were never the limit. The backend held 8, and about one was busy on average.

## What costs the most

These move the number more than anything else, so your own figure depends on them:

- **Claude Code.** A tool call costs the database more than any request the web app makes, for the reason above. One person in ten had a connection here. With more, expect a lower number.
- **Canvases on a busy cluster.** Each status report makes every canvas on that cluster read its apps again. More clusters, or fewer apps on each, spread these out.
- **Apps that report.** Every app's status is written again whenever its CPU or memory reading changes, which is every 15 seconds for an app under load. This costs little by itself, but it is what sets off the canvases.
- **Observability.** Each chart or log read is a round trip to the cluster's agent, and the backend reads each agent's messages one at a time. While it stores a cluster's status, that cluster's charts wait.

## What this doesn't tell you

- **Builds, scans and base image updates.** The fleet's apps run images, and scanning is off.
- **ClickHouse.** The stand-in agents answer every telemetry query in 50 ms with no rows. A real store adds its own time to **Observability**.
- **More than one replica.**
- **A real network.** Everything ran on one machine.
- **The fleet's own limit.** The fleet was fixed at 10 clusters and 3,000 apps. A larger one leaves less room for people.
- **Sign-in.** People were already signed in. Your identity provider handles the sign-in rush at 9 in the morning.
- **More than about 800 people on one machine.** The test setup starts to get in the way there.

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
