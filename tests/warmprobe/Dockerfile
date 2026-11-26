# syntax=docker/dockerfile:1
#
# The warm-runner probe (README.md). Its base images come from versions.env
# through build arguments, as the platform's images do; nothing is pinned here.
# Build from the repository root:
#
#   . ./versions.env
#   docker build --platform linux/amd64 -f tests/warmprobe/Dockerfile \
#     --build-arg GO_IMAGE="$RUNNER_GO_IMAGE" --build-arg BASE_IMAGE="$RUNNER_BASE_IMAGE" \
#     -t <registry>/<path>/warmprobe:<tag> .
ARG GO_IMAGE
ARG BASE_IMAGE

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
WORKDIR /src
ENV CGO_ENABLED=0 GOOS=linux GOFLAGS=-mod=readonly
COPY go.mod go.sum ./
RUN go mod download
COPY tests/warmprobe ./tests/warmprobe
ARG TARGETARCH
RUN GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/warmprobe ./tests/warmprobe

# The runner image's base, run as root like the runner, with the directory of the
# warm runner's reuse marker.
FROM ${BASE_IMAGE}
COPY --from=build /out/warmprobe /usr/local/bin/warmprobe
RUN mkdir -p /var/lib/specplan
ENTRYPOINT ["/usr/local/bin/warmprobe"]
CMD ["restart"]
