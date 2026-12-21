# The website: one static Go binary, forever-web (web/cmd/forever-web), on distroless. Built from the repository's
# root, where go.mod is:
#   docker build -f web/Dockerfile -t forever-web .
# The builder runs on the build machine's own platform and cross-compiles for the target's (TARGETOS/TARGETARCH), so
# an arm64 image builds quickly on amd64 and natively on arm64 (web-image.yml, the Graviton nodes).
#
# The runtime is gcr.io/distroless/static: CA certificates, tzdata (TZ), /tmp (the WowUp and community caches) and
# nothing else: no shell, no package manager. It runs as uid 10001, as the Python image did, from /srv, where the
# static files are; the templates are embedded in the binary. forever-web is on PATH, so a pod runs its other modes
# with no shell: `forever-web admin` (k8s/admin), `forever-web authenticator` (ForeverDeploy's `forever
# authenticator`), `forever-web addons DIR`. /certs, /downloads, /addons, /news and /games are mounted.

############################ build ############################
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
ARG TARGETOS TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY web ./web
RUN --mount=type=cache,target=/root/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/forever-web ./web/cmd/forever-web

############################ runtime ############################
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --from=build /out/forever-web /usr/local/bin/forever-web
WORKDIR /srv
COPY web/static ./static
USER 10001:10001
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=3s CMD ["forever-web", "healthcheck"]
ENTRYPOINT ["forever-web"]
