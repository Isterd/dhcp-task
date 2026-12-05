# Runtime image of dnsmgrd and dnsctl, for the two-node demo
# (deploy/compose). The toolchain image for make targets is build/Dockerfile.
FROM golang:1.26-bookworm AS build

ENV GOTOOLCHAIN=local CGO_ENABLED=0
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -trimpath -o /out/dnsmgrd ./cmd/dnsmgrd \
    && go build -trimpath -o /out/dnsctl ./client

FROM debian:bookworm-slim

COPY --from=build /out/dnsmgrd /out/dnsctl /usr/local/bin/

ENTRYPOINT ["/usr/local/bin/dnsmgrd"]
CMD ["--config", "/etc/dnsmgr/config.yaml"]
