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

Nothing here names an account: the registry, the image tag, the launcher download URLs and the addons list belong to
one deployment, so they go in a kustomization of your own, outside the repository, that uses this directory as a
resource (kustomize needs a relative path to it, and `--load-restrictor LoadRestrictionsNone` to follow it):

```yaml
# ~/.config/forever/eks/web/kustomization.yaml (for example)
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
namespace: forever
resources:
  - ../../../../path/to/ForeverCoreLauncher/k8s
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

## Deploying

The cluster's nodes are arm64 (Graviton). From a clean `main`, on an arm64 machine (or with `--platform linux/arm64`):

```sh
REG=$(terraform -chdir=<ForeverCore>/docker/terraform output -raw ecr_registry)
TAG=$(git rev-parse --short HEAD)
aws ecr get-login-password | docker login -u AWS --password-stdin "$REG"
docker build -t "$REG/forever-web:$TAG" web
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
one the sign-up rate limit reads (`web/app/main.py`, `client_ip`), so the limit is per player, not per load balancer.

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
`breaking-news.support.blizzard.com/service/…`. When a player's PC sends that name to this website (plain HTTP on
port 80: the game refuses the server's own certificate), `/service/…` answers with the server's news, read from the
optional ConfigMap `forever-breaking-news` (`web/app/breakingnews.py`). It is not in git, so an apply never puts old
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
game's SimpleHTML frame, not a browser: `h1`–`h3`, `p`, `br`, `a` and `align=` work, colours are
`|cffRRGGBB…|r` and icons `|TInterface\Icons\<name>:<size>|t`; `img`, `b`, `font`, CSS and scripts do not.

Check what the game will get:

```sh
curl -s http://<website>/service/wow_forever/public/us/enUS
```
