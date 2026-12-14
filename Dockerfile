FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# Reported by `sandtrap platform status`. `sandtrap-ops image publish` passes the
# image tag; a plain `docker build` reports "dev".
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/sandtrap ./cmd/sandtrap

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/sandtrap /sandtrap
COPY fixtures/http-api/catalog.json /catalog/http-api/catalog.json
COPY fixtures/dependency-emulator/catalog.json /catalog/dependency-emulator/catalog.json
ENV SANDTRAP_CATALOG_ROOT=/catalog
USER nonroot:nonroot
ENTRYPOINT ["/sandtrap"]
CMD ["controller"]
