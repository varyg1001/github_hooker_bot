FROM golang:1.26-alpine AS builder
WORKDIR /app
COPY . ./
RUN go mod download && CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bin/github_hooker_bot . && mkdir data

FROM scratch
WORKDIR /app
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /bin/github_hooker_bot ./
COPY --from=builder --chown=1000:1000 /app/data /app/data
USER 1000:1000
ENTRYPOINT ["/app/github_hooker_bot"]
