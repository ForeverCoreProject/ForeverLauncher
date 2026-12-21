# The website in the server's EKS cluster

The sign-up website and the launcher's admin API run in the ForeverCore server's AWS EKS cluster and `forever`
namespace (ForeverCore, branch `eks`: `docker/terraform` and `docker/k8s/README.md`, "AWS EKS"). Set the server up
first: it creates the namespace, `forever-env`, `forever-secrets` and `forever-certs`, which the website reads, and
terraform creates the ECR repository `forever-web` and installs the AWS Load Balancer Controller.

| File | What it is |
|---|---|
| `kustomization.yaml` | The three files below in namespace `forever`, with the bare image name `forever-web`. |
| `rbac.yaml` | The ServiceAccount `forever-web` and its Role for the admin API (below). |
| `web.yaml` | The Deployment and its Service on port 8000; the CA certificate (players download it) from `forever-certs`. |
| `ingress.yaml` | An internet-facing ALB, HTTP on port 80, named `forever-web` (terraform's DNS looks it up by that name). |
| `admin/` | The administrators' page, a separate kustomization ("Admin page" below). |

Nothing here names an account: the registry, the image tag, the launcher download URLs and the addons list belong to
one deployment, so they go in a kustomization of your own, outside the repository, that uses this directory as a
resource (kustomize needs a relative path to it, and `--load-restrictor LoadRestrictionsNone` to follow it):

```yaml
# ~/.config/forever/eks/web/kustomization.yaml (for example)
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: forever
resources:
  - ../../../../path/to/ForeverLauncher/k8s
images:
  - name: forever-web
    newName: <account>.dkr.ecr.<region>.amazonaws.com/forever-web   # terraform output -raw ecr_registry
    newTag: "<commit>"
patches:
  - target: { kind: Deployment, name: web }
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/env/-
        value: { name: LAUNCHER_MAC_URL, value: "https://<launcher_downloads_domain>/launchers/<file>" }
```

## Admin page

`k8s/admin` runs the administrators' web page (`forever-web admin`, `web/internal/site/adminsite*.go`) from the same image, as its own Deployment
(`forever-admin`) with its own ServiceAccount: the public website gets none of its rights. Sign-in is the game login
(bnetserver's password step, then its authenticator step): an account needs an authenticator and SecurityLevel 3 on all
realms (`account_access.RealmID` -1). Every sign-in and action is logged as one JSON line on `forever-admin.audit`.

It reads the realm groups named in `ADMIN_GROUPS` (their world servers, who is online), the Argo CD applications and the
Kargo stages, and acts only at run time: restart a world server (the realm's name to confirm while players are online),
announce on a realm, and promote a release through Kargo (a `Promotion`, which commits to git; to `live` it asks for
confirmation while players are online). It never applies manifests, so Argo CD has nothing to undo.

Its Roles name your namespaces, so your kustomization adds them (ForeverDeploy's `k8s/admin` does):
`get`/`list`/`patch` deployments, `get`/`list` pods and `get` configmaps in each realm group; `get`/`list`/`patch` applications in `argocd`
(`patch`: the Sync button); `get`/`list` stages and freights, `promote` stages (Kargo's own
right, which its webhook checks) and `create` promotions in the Kargo project.

**Settings** are changed through pull requests on the deployment's site repo, never in the cluster: the page reads a
realm's settings from its ConfigMaps and opens a pull request on the site repo Argo CD deploys from (or `SETTINGS_REPO`, owner/name) that edits
`settings/<group>-<ruleset>/forever-env.yaml` or `overrides.yaml` (ForeverDeploy's `make gitops` makes them and names
them in the realm's overlay). It needs the Secret `forever-admin-github` (key `token`): a fine-grained GitHub token for
that repository alone with Contents and Pull requests read and write. Without it the tab shows the settings and
changes nothing. The Releases tab's Sync button applies a merged change (Argo CD's own sync), and a restart makes the
realm read it.

Behind CloudFront (ForeverDeploy's `terraform/edge.tf`), set `CLIENT_IP_HEADER=cloudfront-viewer-address` on the
website and the admin page, so sign-up and sign-in limits count each visitor rather than CloudFront's own addresses,
and `ADMIN_SECURE_COOKIES=auto`, so the admin page's cookies are Secure over HTTPS and still work through a
port-forward. Set the header only where CloudFront is the way in: a visitor reaching the server directly can write it.

Where the website's ALB also stays public (launchers built with its `http://` address), put a random secret in
`forever-web-secrets` as `CLIENT_IP_SECRET` and have CloudFront send it as the custom origin header `x-forever-origin`:
the website then believes `CLIENT_IP_HEADER` only on requests carrying it, and names every other request by the
address the ALB appends to `X-Forwarded-For`. With the website's origin request policy forwarding viewer headers only,
`CLIENT_IP_HEADER=x-forever-viewer` set by a CloudFront Function (`event.viewer.ip`) names the visitor; any header but
`cloudfront-viewer-address` holds the bare address.

```sh
kubectl -n <login namespace> patch secret forever-web-secrets \
  -p "{\"stringData\":{\"CLIENT_IP_SECRET\":\"$(openssl rand -hex 32)\"}}"
```

There is no Ingress yet: a password and an authenticator code must not cross the internet without HTTPS. Reach it with
`kubectl port-forward -n <login namespace> svc/forever-admin 8001` and open http://localhost:8001. With a domain and
its certificate, add an HTTPS Ingress and set `ADMIN_SECURE_COOKIES=1`.

## Deploying

The **Website image** workflow (`.github/workflows/web-image.yml`) builds and pushes the image for you, once the
repository variables `AWS_ECR_PUSH_ROLE_ARN`, `AWS_ACCOUNT_ID` (and optionally `AWS_REGION`) are set from the
deployment's `terraform output`: `forever-web:vX.Y.Z` for each release, which is what to deploy (pin the kustomization
at the same `vX.Y.Z`), and `forever-web:<short SHA>` for every commit on `main`, for a fix that cannot wait for the next
release. Its run summary names the tag and ref to deploy.

By hand instead (a fork without those variables, or a commit that is not on `main`): the cluster's nodes are arm64
(Graviton). From a clean checkout, on an arm64 machine (or with `--platform linux/arm64`):

```sh
REG=$(terraform -chdir=<ForeverCore>/docker/terraform output -raw ecr_registry)
TAG=$(git rev-parse --short HEAD)
aws ecr get-login-password | docker login -u AWS --password-stdin "$REG"
docker build -f web/Dockerfile -t "$REG/forever-web:$TAG" .   # from the repository's root
docker push "$REG/forever-web:$TAG"
```

The first time, create the website's own SOAP password:

```sh
kubectl --context forever -n forever create secret generic forever-web-secrets \
  --from-literal=SOAP_PASSWORD="$(openssl rand -hex 16)"
```

Then set `newTag` to `$TAG` in your kustomization and apply it:

```sh
kubectl kustomize --load-restrictor LoadRestrictionsNone <your kustomization> | kubectl --context forever diff -f -
kubectl kustomize --load-restrictor LoadRestrictionsNone <your kustomization> | kubectl --context forever apply -f -
kubectl --context forever -n forever rollout status deploy/web
kubectl --context forever -n forever get ingress web   # ADDRESS: the ALB, after a minute or two the first time
```

Always change the tag in the kustomization rather than with `kubectl set image`: the next apply would put the old
tag back.

The website reads the server's `forever-env` ConfigMap (PUBLIC_ADDRESS, REALM_NAME, …) and `DB_PASSWORD` from
`forever-secrets`; it creates its SOAP admin account in the auth database on start, once the worldserver has finished
its first database import. The ALB appends the player's address as the last `X-Forwarded-For` entry, which is the
one the sign-up rate limit reads (`web/internal/site`, `clientIPOf`), so the limit is per player, not per load balancer.

A deployment pins what the website offers rather than following the latest releases: `LAUNCHER_TAG` (e.g. `v1.5.0`,
beside `LAUNCHER_REPO`, in `forever-env` or an `env` patch on the `web` Deployment) pins the launcher's downloads,
self-update and patch notes; a `"tag"` in a `sources.json` entry pins that community addon (see "The Addons tab").

## HTTPS

With a domain in Route 53 (ForeverCore terraform `domain` + `hosted_zone_id`), terraform issues an ACM certificate;
patch the Ingress in your kustomization:

```yaml
alb.ingress.kubernetes.io/listen-ports: '[{"HTTP": 80}, {"HTTPS": 443}]'
alb.ingress.kubernetes.io/ssl-redirect: "443"
alb.ingress.kubernetes.io/certificate-arn: <terraform output -raw website_certificate_arn>
```

then set `website_alb_ready = true` and `terraform apply` again: it points `<domain>` and `www.<domain>` at the ALB.

## The admin API's permissions

The Role lets the website scale and restart only the worldserver and bnetserver Deployments (and the bots' `bot-chat`
and `llama-gpu`), read pods, and merge-patch the server's `forever-env` and `overrides` ConfigMaps: the launcher's
admin API (`docs/ADMIN_API.md`, "Kubernetes permissions") uses it. It is plain namespaced RBAC with the pod's own
ServiceAccount token.

The realm and the bots' chat model may run in namespaces of their own: set `REALM_NAMESPACE` (the world server's, with
its `forever-env` and `overrides`), `WORLD_WORKLOAD` (its Deployment or StatefulSet, when not named `worldserver`) and
`BOTS_NAMESPACE` (`bot-chat`, `llama-gpu`) on the website (and `REALM_ENV_CONFIGMAP`, `REALM_OVERRIDES_CONFIGMAP` when the
realm's settings are not named `forever-env` and `overrides`), and give its ServiceAccount the same Role in each of those
namespaces, bound to `forever-web` of the website's own. Unset, they are the website's namespace.

## The Addons tab

The website reads the server's own addons from `/addons` (zips, `catalog.json`, the optional `sources.json` of
community GitHub repositories; README: "The Addons tab"). Mount them from a ConfigMap in your kustomization:

```yaml
configMapGenerator:
  - name: web-addons
    files: [sources.json]
patches:
  - target: { kind: Deployment, name: web }
    patch: |-
      - op: add
        path: /spec/template/spec/volumes/-
        value: { name: addons, configMap: { name: web-addons } }
      - op: add
        path: /spec/template/spec/containers/0/volumeMounts/-
        value: { name: addons, mountPath: /addons, readOnly: true }
```

WowUp Hub is on by default. CurseForge stays off until its key is in the `curseforge` secret:

```sh
kubectl --context forever -n forever create secret generic curseforge --from-file=apiKey=/dev/stdin
```

## Breaking News

The game downloads the Breaking News box on the login and character screens from
`https://breaking-news.support.blizzard.com/service/…`. When the launcher starts the game it overwrites that URL in
the game's memory with `http://<server address>/service/%s/%s/%s/%s` (`app/src-tauri/src/patcher`, and
`app/macos/keypatch.c` on macOS): nothing on disk or in the hosts file changes, so retail keeps Blizzard's news. Plain
HTTP, because the download refuses the server's own certificate; the address must fit the client's string (35
characters at most, an IP or a short name). Port 80 on that address is the game NLB's port `news`, which ForeverCore's
`game-lb.yaml` sends to this pod (`web.yaml` labels it `forever.game/public` and names its port `news`). `/service/…`
answers with the server's news, read from the optional ConfigMap `forever-breaking-news` (`web/internal/breakingnews`). It is not in git, so an apply never puts old
news back; with no ConfigMap, or an empty one, the box is not shown.

```sh
# set or replace the news: plain text (a blank line starts a paragraph) or breaking_news.html (wins over the text)
kubectl --context forever -n forever create configmap forever-breaking-news \
  --from-file=breaking_news.txt=./news.txt --dry-run=client -o yaml | kubectl --context forever apply -f -
# no box
kubectl --context forever -n forever delete configmap forever-breaking-news
```

No restart is needed: the kubelet updates the mounted files within about a minute and every request reads them
again. Players see the change the next time the login or character screen downloads the news. The box is the
game's SimpleHTML frame, not a browser: `h1`–`h3`, `p`, `br`, `a` and `align=` work, colors are
`|cffRRGGBB…|r` and icons `|TInterface\Icons\<name>:<size>|t`; `img`, `b`, `font`, CSS and scripts do not.

The same ConfigMap may carry `launcher_news.json`, the News cards of the website and of the launcher's home page
(README: "News"; `web/internal/launchernews`). Without it, both show their built-in cards. Add it with the
Breaking News file, since `create configmap` replaces the whole ConfigMap:

```sh
kubectl --context forever -n forever create configmap forever-breaking-news \
  --from-file=breaking_news.txt=./news.txt --from-file=launcher_news.json=./launcher_news.json \
  --dry-run=client -o yaml | kubectl --context forever apply -f -
```

Check what the game will get (the client asks for `/service/wow-forever-client/live/<region>/<locale>`):

```sh
curl -s http://<server address>/service/wow-forever-client/live/us/en-US
```
