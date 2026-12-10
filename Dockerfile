# Build: static Go binaries, no CGO.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN for c in crawler report provision; do \
      CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/$c ./cmd/$c || exit 1; \
    done

# Run: CA certificates + time zone data, nothing else.
FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/crawler /out/report /out/provision /usr/local/bin/
WORKDIR /data
ENTRYPOINT ["crawler"]
CMD ["-sites", "/config/sites.yaml", "-blocklist", "/config/blocklist.txt", "-runs", "/data/runs"]
