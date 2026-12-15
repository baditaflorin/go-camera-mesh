# camhub in a container: small, non-root, read-only filesystem.
#   docker build -t camhub .
#   docker run -d --name camhub --restart unless-stopped -p 80:80 -p 443:443 \
#     -v camhub-data:/data --read-only --cap-drop ALL --security-opt no-new-privileges \
#     camhub serve -domain cams.example.org
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /camhub ./cmd/camhub && mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /camhub /camhub
# the data directory is owned by the non-root user, so a new volume mounted on it is writable
COPY --from=build --chown=65532:65532 /data /data
# ports 80 and 443 are bound inside the container by the non-root user through the container's own sysctl
# (net.ipv4.ip_unprivileged_port_start=0 is the default in current Docker); the data lives in a volume
ENV CAMHUB_DATA=/data CAMHUB_HTTP_ADDR=:80 CAMHUB_HTTPS_ADDR=:443
VOLUME /data
EXPOSE 80 443
ENTRYPOINT ["/camhub"]
