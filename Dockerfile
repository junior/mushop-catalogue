# The machine that builds compiles for the other processors as well, so an image
# for arm64 needs no emulation on amd64.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY internal internal
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /mushop-catalogue .
# Parts of Go and of the driver for PostgreSQL are in the program, and their
# licenses ask for these copies.
RUN mkdir /licenses \
 && cp /usr/local/go/LICENSE /licenses/go \
 && cp "$(go list -m -f '{{.Dir}}' github.com/lib/pq)/LICENSE" /licenses/pq

# No shell and no tools: the program, and the list of certificate authorities,
# without which it could not check the certificate of a database.
FROM scratch
ARG VERSION=dev
LABEL org.opencontainers.image.title="mushop-catalogue" \
      org.opencontainers.image.description="The products of the MuShop demo shop, in a PostgreSQL database" \
      org.opencontainers.image.source="https://github.com/junior/mushop-catalogue" \
      org.opencontainers.image.version="$VERSION" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /licenses /licenses
COPY LICENSE /licenses/mushop-catalogue
COPY --from=build /mushop-catalogue /
USER 65532:65532
# 8080 is for the shop, 8081 for health and metrics. Without these two settings
# only the container itself could reach them.
ENV MUSHOP_LISTEN=:8080 MUSHOP_OPS_LISTEN=:8081
EXPOSE 8080 8081
ENTRYPOINT ["/mushop-catalogue"]
