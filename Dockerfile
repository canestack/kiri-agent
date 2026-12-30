# The agent is one static binary. Build it first, for each arch:
#   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/kiri-agent-linux-amd64 .
#   CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/kiri-agent-linux-arm64 .
FROM alpine:3.21 AS certs
RUN apk add --no-cache ca-certificates

FROM scratch
ARG TARGETARCH=arm64
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY dist/kiri-agent-linux-${TARGETARCH} /kiri-agent
USER 65532:65532
ENTRYPOINT ["/kiri-agent"]
