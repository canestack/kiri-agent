# The agent is one static binary. Build it first, for each arch:
#   CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/kiri-agent-linux-arm64 .
FROM scratch
ARG TARGETARCH=arm64
COPY dist/kiri-agent-linux-${TARGETARCH} /kiri-agent
USER 65532:65532
ENTRYPOINT ["/kiri-agent"]
