FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath \
    -o /out/qubership-nifi-git-service ./cmd/qubership-nifi-git-service

FROM ghcr.io/netcracker/qubership-core-base:alpine-2.6.2@sha256:e8f95ea40d06ac086ab2e378d610ffd1e8df1c79bbd475af299800551de7a766
COPY --chown=10001:0 --chmod=555 --from=builder /out/qubership-nifi-git-service /app/qubership-nifi-git-service
COPY --chown=10001:0 --chmod=444 application.yaml /app/application.yaml
USER 10001:0
EXPOSE 8080
CMD ["/app/qubership-nifi-git-service"]
