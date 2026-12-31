FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine AS go-builder

ARG CI_COMMIT_TAG=unset
ARG GIT_COMMIT=unset
ARG BUILD_TIME=unset
ARG BUILD_TAGS=""
ARG TARGETOS
ARG TARGETARCH

WORKDIR /app

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS="${TARGETOS:-$(go env GOOS)}" GOARCH="${TARGETARCH:-$(go env GOARCH)}" go build \
    -trimpath \
    -buildvcs=false \
    -tags "${BUILD_TAGS}" \
    -ldflags="-s -w \
              -X 'kretto-mcp/version.Release=${CI_COMMIT_TAG}' \
              -X 'kretto-mcp/version.Commit=${GIT_COMMIT}' \
              -X 'kretto-mcp/version.BuildTime=${BUILD_TIME}'" \
    -o kretto-mcp \
    .

FROM alpine:3.24.4

# Ownership marker of the MCP Registry: the label value must match the server name in server.json.
LABEL io.modelcontextprotocol.server.name="io.github.kretto-io/kretto-mcp"

# ca-certificates are needed for outgoing TLS: the kretto API over https and the OTLP collector.
RUN apk --no-cache add ca-certificates && \
    addgroup -S appgroup && adduser -S appuser -G appgroup

WORKDIR /app

COPY --from=go-builder /app/kretto-mcp ./kretto-mcp

USER appuser

ENTRYPOINT ["/app/kretto-mcp"]
