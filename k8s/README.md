# The website in the ForeverCore kind cluster

Adds the sign-up website to the kind cluster the ForeverCore server runs in (ForeverCore, branch `docker`:
`docker/k8s/README.md`). Set the server up first; the cluster already maps the website's port 8088 and mounts the
server's certificates at `/forever/certs`.

```sh
docker compose build            # produces forever-web:latest
kind load docker-image forever-web:latest --name wow-forever

kubectl --context kind-wow-forever -n forever create secret generic forever-web-secrets \
  --from-literal=SOAP_PASSWORD="$(openssl rand -hex 16)"

kubectl --context kind-wow-forever -n forever apply -f k8s/web.yaml
```

Sign up at `http://127.0.0.1:8088`. The website reads the server's `forever-env` ConfigMap (PUBLIC_ADDRESS,
REALM_NAME, …) and the server's `DB_PASSWORD` from `forever-secrets`; it creates its SOAP admin account in the
auth database on start, once the worldserver has finished its first database import.

`web.yaml` also creates the ServiceAccount `forever-web` and a Role that lets the website scale and restart only
the worldserver and bnetserver Deployments and read pods: the launcher's admin API (`docs/ADMIN_API.md`) uses it.

## The Addons tab

The website reads the server's own addons from `/addons` (zips, `catalog.json`, the optional `sources.json` of
community GitHub repositories; README: "The Addons tab"). In the cluster, put them in the image as a thin layer on
top of the website image, then load it as above:

```sh
mkdir -p /tmp/web-addons/addons && cp /path/to/addons/* /tmp/web-addons/addons/
printf 'FROM forever-web:latest\nCOPY addons /addons\n' > /tmp/web-addons/Dockerfile
docker build -t forever-web:addons /tmp/web-addons
kind load docker-image forever-web:addons --name wow-forever
kubectl --context kind-wow-forever -n forever set image deploy/web web=forever-web:addons
```

WowUp Hub is on by default. CurseForge stays off until its key is in the `curseforge` secret:

```sh
kubectl --context kind-wow-forever -n forever create secret generic curseforge --from-file=apiKey=/dev/stdin
```
