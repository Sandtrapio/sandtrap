FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go telemetry.go hydro_probe.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/http-api-fixture .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/http-api-fixture /http-api-fixture
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/http-api-fixture"]
