---
title: For users
description: Problems you may meet while working on apps, the messages aduana shows, and how to fix them.
sidebar:
  order: 1
---

Each entry starts with what you see. Messages are quoted as aduana writes them; parts in angle brackets, such as `<app>`, are filled in with real names.

These are problems you can fix yourself, or with someone in your team. For problems with clusters, agents and the platform itself, see [Troubleshooting for operators](/docs/troubleshooting/operators/).

## Access

### "you don't have permission to do this"

**Symptom:** An action fails with `you don't have permission to do this: it needs "<description>" (<permission>)`.

**Cause:** You lack the permission it names. Project permissions come from your Teams and can be limited to some environments. Other permissions come from your role.

**Fix:** Ask a maintainer of your team, or an Admin, for that permission. See [Access](/docs/user-guide/access/).

### A project returns "not found"

**Symptom:** A link to a project shows nothing, or the API returns 404 `not found`.

**Cause:** You can't see that project. aduana answers 404, not 403, so it doesn't reveal which projects exist.

**Fix:** Ask someone on the project to add one of your Teams to it in **Access to `<project>`**.

## Deploys and approvals

### "This image runs as root, which isn't allowed here"

**Symptom:** The app never starts and shows `This image runs as root, which isn't allowed here. Use an image that runs as a normal user.`

**Cause:** aduana runs every container as a non-root user.

**Fix:** Use an image built to run as a normal user, such as `nginx/nginx-unprivileged:alpine` on port 8080, or add a `USER` line to your Dockerfile.

### "can't roll back to revision"

**Symptom:** A rollback fails with `can't roll back to revision <number>: it uses secrets that were deleted and whose values are gone (<names>). Set them again on the app, change its settings to what you need, and deploy`.

**Cause:** Someone deleted those secrets before aduana kept the values of deleted secrets. The app would start without them. Nothing was changed.

**Fix:** Set the named secrets again on the app's **Variables** tab, set its image and other settings to what the old revision used, and deploy. See [Delete a secret](/docs/user-guide/variables-and-secrets/#delete-a-secret).

### "We couldn't download this image"

**Symptom:** The app shows `We couldn't download this image. Check its name and that it's public.`

**Cause:** The image name or tag is wrong, or the image is private and no registry on **Image Registries** covers it.

**Fix:** Check the image name. For a private image, ask whoever manages registries to add credentials for its address. Credentials reach running apps without a deploy.

### "isn't an allowed image registry"

**Symptom:** Adding or deploying an image app fails with `<app> can't run <image>: <host> isn't an allowed image registry. Ask whoever manages image registries to add it`.

**Cause:** Image apps may only use registries on the allowlist. There are no wildcard hosts.

**Fix:** Ask someone with `registry:manage` to add the registry's exact address on **Image Registries**. Apps built from a repo don't need this.

### Other app statuses

| Status | Fix |
| --- | --- |
| `The app keeps crashing on start. Check its logs.` | Open its logs. Check the start command, port and variables |
| `The app ran out of memory. Give it more memory in its settings.` | Raise the memory in **Settings**, then deploy |
| `There isn't enough capacity to start this app right now.` | Lower its resources or instances, or ask for more cluster capacity |

### "this changed after it was requested. Ask for a new deploy"

**Symptom:** Approving a deploy request fails with this message.

**Cause:** The changes were edited after the request was made. An approval only covers exactly what was requested.

**Fix:** The requester deploys again to make a new request.

### "someone else must approve your own request"

**Symptom:** You can't approve your own deploy request.

**Cause:** Self-approval is off for the environment.

**Fix:** Ask someone else with `app:approve`, or ask someone with `environment:manage` to turn on **Let people approve their own deploys**.

### "these changes are already waiting for approval"

**Symptom:** Requesting a deploy fails with this message.

**Cause:** The same changes already have an open request.

**Fix:** Wait for an approver, or change something and request again.

### Variable references are refused

**Symptom:** Saving variables fails with a message such as `<VAR> references <app>.<NAME>, but there's no app called <app> in this environment`, or `<VAR> references <app>.<NAME>, but <app> has no variable or secret called <NAME>`.

**Cause:** `${{ app.NAME }}` references resolve within one environment, to a variable or secret that exists.

**Fix:** Check the app and variable names. To reach an app in another environment, use its external endpoint.

### "can't be deleted while other apps reference it"

**Symptom:** Deleting an app fails with `<app> can't be deleted while other apps reference it: <apps>. Remove those references and deploy first`.

**Fix:** Remove the references it lists, deploy, then delete the app.

### "delete this environment's apps first"

**Symptom:** Deleting an environment fails with this message.

**Fix:** Delete its apps first. If it has PR environments, turn PR environments off and wait for them to go.

### Placement errors

**Symptom:** Creating an environment or changing a cluster's placement fails with one of:

- `<cluster> doesn't run the <name> environment. It runs <environments>`
- `the prod environment only runs on clusters set aside for it, and <cluster> isn't one`
- `<cluster> doesn't run this project's environments`
- `<cluster> still runs <environment> in <project>, …. Delete those environments first, or keep them in`

**Cause:** Each cluster runs only the environments and projects set on its **Placement** tab. `prod` runs only on clusters that list it.

**Fix:** Pick another cluster, or ask whoever manages clusters to add the environment name or project. To narrow a cluster, first delete the environments the error names. See [Register a cluster](/docs/operator/deployment/register-a-cluster/#placement).

## Networking & domains

### An external endpoint shows "Waiting for approval"

**Symptom:** A route shows **Waiting for approval** in **Settings**, and the canvas draws a dashed amber edge from **World**. The address doesn't serve.

**Cause:** The domain requires approval. Routes waiting for approval are left out of what's deployed.

**Fix:** Ask someone with `domain:manage` to approve it under **Domains**, **Requests**. aduana sends no notification, so tell them.

### "isn't allowed to use"

**Symptom:** Adding a route fails with `this project isn't allowed to use <domain>. Ask whoever manages domains to add it`.

**Fix:** Ask someone with `domain:manage` to add your project under **Who can use it** for that domain.

### "is already used"

**Symptom:** Adding a route fails with `<url> is already used by <app> in <project> (<environment>)`, or with `<host> is already used on the <cluster> cluster, by <app> in <project> (<environment>). A hostname is served by one cluster`.

**Cause:** Another app already serves that host and path. A hostname can only be served by one cluster.

**Fix:** Choose another host name or path.

## Builds & CI

### A build is skipped

**Symptom:** A repo app's build shows `skipped` with one of:

| Message | Cause |
| --- | --- |
| `CI failed: <checks>` | A check failed |
| `Couldn't read CI status within 2 hours: <error>` | aduana couldn't reach the Git server or read the commit's checks |
| `CI didn't report a result within 2 hours.` | A check never finished |
| `A newer commit replaced it.` | A newer commit arrived while this one waited |

**Cause:** **Wait for CI** is on.

**Fix:** Fix the check and push again, or choose **Build now**, which builds without waiting. Make sure the Git token can read build statuses: repo read on Bitbucket; on GitHub, `repo` for a classic token, or Commit statuses and Checks read for a fine-grained one.

## Security scanning

### "Scanning … · deploys once it passes"

**Symptom:** You pressed **Deploy**, and the changes bar shows a scan instead of a rollout.

**Cause:** The app's security gate is on and the image is new to the app, so aduana scans it first.

**Fix:** Nothing. It deploys by itself once the scan passes, usually within a few minutes. If you change one of the apps before that, the deploy is called off: deploy again.

### "the security gate blocks its image"

**Symptom:** A deploy is refused with `<app> can't deploy: the security gate blocks its image, which has <findings>. Fix the image, or ask your security team to ignore the findings that don't affect it.`

**Cause:** The image has open vulnerabilities at or above the app's gate severity, or secrets in its files, that the app doesn't ignore.

**Fix:** Update the image's packages or remove the secrets, then deploy the new image. Someone with `environment:security` can [ignore a finding](/docs/user-guide/security/#ignore-a-finding) that doesn't affect the app, for up to 30 days, or change the app's gate on its **Vulnerabilities** tab. Rollbacks aren't checked, so you can always roll back.

### Scan now is refused

| Message | Fix |
| --- | --- |
| `This image is already being checked.` | Wait for the running scan |
| `This app has no deployed image to scan yet. Deploy it first.` | Deploy the app |
| `Security scanning is turned off on this platform.` | An operator set `ADUANA_SCANNING=off` |

**Scan now** also needs the `app:deploy` permission in that environment.

## Volumes

### "a volume can grow but not shrink"

**Symptom:** Saving a smaller volume fails with `a volume can grow but not shrink. It's <N> Gi now`.

**Fix:** Keep the size, or make it larger. Sizes are 1 to 100 Gi per instance.

## When to ask your platform team

Some messages come from the platform, not your app. Send them to your platform team as they are:

- The canvas shows **Unreachable, deploys will wait**.
- A setting or deploy fails with "… needs the cluster agent at version X or later".
- A public URL hangs and then returns a 503, while the app shows **Running**.
- A build fails with "this cluster needs a registry before it can build apps".

Your platform team can find each of these in [Troubleshooting for operators](/docs/troubleshooting/operators/).
