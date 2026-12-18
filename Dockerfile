# Build from the Luminyra workspace root, so that berth compiles against the
# local libraries listed in go.work rather than published releases:
#
#	make image
#	docker build -f berth/Dockerfile ..        (from the berth directory)
#
# The image runs remote plugins, and hosted ones in isle sandboxes, which
# use deploy/host.Dockerfile's image. It has no Bun: hosted.runtime =
# "process" needs an image that adds one.
FROM golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS build

ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
ENV CGO_ENABLED=0

WORKDIR /src
COPY . .
WORKDIR /src/berth
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -o /out/berth ./cmd/berth

FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

COPY --from=build /out/berth /berth
USER 65532:65532
EXPOSE 8080/tcp 8081/tcp 9090/tcp 9100/tcp
ENTRYPOINT ["/berth"]
CMD ["-config", "/etc/berth/berth.toml"]
