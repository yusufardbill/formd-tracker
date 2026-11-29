FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/actor .

# distroless/static sudah berisi sertifikat CA, dan binary membawa data zona waktu sendiri.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/actor /actor
ENTRYPOINT ["/actor"]
