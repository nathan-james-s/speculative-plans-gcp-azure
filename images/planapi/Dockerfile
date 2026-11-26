# Plan API image. Static binary on a distroless base: no shell, no package manager,
# runs as a non-root user. Both base images come from versions.env, pinned by
# digest, through build arguments (`make image-planapi`, the release workflow);
# nothing is pinned here and there are no defaults, so a build without them fails.
#
#   GO_IMAGE            the Go toolchain image (RUNNER_GO_IMAGE in versions.env)
#   PLANAPI_BASE_IMAGE  the runtime base image
#
# Licence texts are in /usr/share/licenses/specplan: this repository's LICENSE
# and NOTICE, the Go standard library's licence (go/), and each linked Go
# module's (go-modules/, listed in go-modules.txt). The build fails if any is
# missing; images/runner/smoke.sh checks them in the built image.
ARG GO_IMAGE
ARG PLANAPI_BASE_IMAGE

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETARCH
RUN GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w -buildid=" -o /out/planapi ./cmd/planapi
# The licences of the standard library and of every module linked into the
# Plan API, from the module cache; fails if one has none. The base image has
# no shell, so everything is gathered and checked here.
COPY images/go-licenses.sh /usr/local/bin/go-licenses.sh
COPY LICENSE NOTICE /out/licenses/
RUN GOARCH=${TARGETARCH} sh /usr/local/bin/go-licenses.sh ./cmd/planapi /out/licenses \
 && for f in LICENSE NOTICE go/LICENSE go-modules.txt; do \
      [ -s "/out/licenses/$f" ] || { echo "licence file $f is missing" >&2; exit 1; }; \
    done \
 && chmod -R a+rX,go-w /out/licenses

FROM ${PLANAPI_BASE_IMAGE}
COPY --from=build /out/planapi /planapi
COPY --from=build --chown=root:root /out/licenses/ /usr/share/licenses/specplan/
# 65532 is the distroless "nonroot" user. /tmp is the only path the API writes
# (GET /v1/units extracts a bundle there briefly).
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/planapi"]
