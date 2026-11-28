FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go telemetry.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/dependency-emulator .

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/dependency-emulator /dependency-emulator
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/dependency-emulator"]
