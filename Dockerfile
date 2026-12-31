# The assistant asks Claude through the Ion engine, which on a Claude
# subscription spawns the Claude Code CLI. So the image carries the engine
# binary from its pinned image and the pinned CLI, on a Node base the CLI
# needs, beside the static dispatch binary.
ARG ENGINE_IMAGE=ghcr.io/dsswift/ion/engine:3.8.3
FROM ${ENGINE_IMAGE} AS engine

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS build
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src
# git lets go fetch a module straight from its forge when the module proxy
# does not have it yet, as just after a platformkit release.
RUN apk add --no-cache git
COPY go.mod go.sum ./
RUN go mod download
COPY VERSION ./
COPY cmd ./cmd
COPY internal ./internal
RUN version=$(cut -d' ' -f1 VERSION) \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$version" -o /out/dispatch ./cmd/dispatch

FROM node:22.24.0-alpine3.24
# The Claude Code CLI, for the engine's claude-code backend. The version is
# pinned so a rebuild never changes the agent underneath the assistant.
ARG CLAUDE_CODE_VERSION=2.1.293
# npm and its own packages go once the CLI is in: nothing here runs them.
RUN npm install -g @anthropic-ai/claude-code@${CLAUDE_CODE_VERSION} && npm cache clean --force \
 && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /opt/yarn-* \
      /usr/local/bin/npm /usr/local/bin/npx /usr/local/bin/corepack /usr/local/bin/yarn /usr/local/bin/yarnpkg
# tini is PID 1: the engine `ion prompt` starts outlives it, and the CLI's
# children are reaped when they end.
RUN apk upgrade --no-cache && apk add --no-cache tini ca-certificates
COPY --from=engine /ion /usr/local/bin/ion
COPY --from=build /out/dispatch /app/dispatch
# /data is the desk's volume; /ion is the engine's working directory, kept
# short because the engine puts Unix sockets under it; /home/dispatch is
# HOME, where the CLI keeps its state, already through its first-run setup.
RUN mkdir -p /data /ion /home/dispatch \
 && echo '{"hasCompletedOnboarding":true}' > /home/dispatch/.claude.json \
 && chown -R 65532:65532 /data /ion /home/dispatch
ENV DATA_DIR=/data ION_BIN=/usr/local/bin/ion ION_DATA_DIR=/ion HOME=/home/dispatch
EXPOSE 8080 8081 8082
USER 65532:65532
ENTRYPOINT ["/sbin/tini", "--", "/app/dispatch"]
