# syntax=docker/dockerfile:1@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
ARG GO_IMAGE=golang:1.27.4-bookworm@sha256:ce59b41415e2524ae99926fe1f37ce48ba8c194dcbd2a56a65436cdcefa2bd34
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
COPY vendor ./vendor
COPY . .
RUN mkdir -p /out/var/lib/nekotori/automod-spool
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOPROXY=off GOWORK=off go build -mod=vendor -trimpath -ldflags="-s -w" -o /out/nekotori ./cmd/nekotori \
 && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} GOPROXY=off GOWORK=off go build -mod=vendor -trimpath -ldflags="-s -w" -o /out/nekotori-healthcheck ./cmd/nekotori-healthcheck

FROM ${RUNTIME_IMAGE}
COPY --from=build --chown=65532:65532 /out/nekotori /nekotori
COPY --from=build --chown=65532:65532 /out/nekotori-healthcheck /nekotori-healthcheck
COPY --from=build --chown=65532:65532 /out/var/lib/nekotori /var/lib/nekotori
USER 65532:65532
ENTRYPOINT ["/nekotori"]
