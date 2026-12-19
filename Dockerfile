# Build: one static binary.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go live.html ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/newscrawler .

# Run: CA certificates and the binary. The site list is part of the image,
# so a deploy that changes it rebuilds and restarts the crawler.
FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /out/newscrawler /usr/local/bin/
COPY sites.txt /app/sites.txt
ENTRYPOINT ["newscrawler"]
CMD ["-sites", "/app/sites.txt", "-data", "/data"]
