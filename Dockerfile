FROM golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS builder

ARG VERSION=""
ARG REVISION=""

WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${REVISION}" -o /aiplex-api ./cmd/aiplex-api

# The egress bridge the Helm chart runs by default (templates/egress.yaml).
# Build it with --target egress-extproc; the default target stays the API.
FROM builder AS egress-builder
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X main.commit=${REVISION}" -o /aiplex-egress-extproc ./cmd/aiplex-egress-extproc

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab AS egress-extproc
LABEL org.opencontainers.image.source="https://github.com/vamsiramakrishnan/aiplex"
LABEL org.opencontainers.image.licenses="Apache-2.0"
LABEL org.opencontainers.image.title="aiplex-egress-extproc"
LABEL org.opencontainers.image.description="Envoy ext_proc egress callout bridge for aiplex"
COPY --from=egress-builder /aiplex-egress-extproc /aiplex-egress-extproc
USER 65532:65532
ENTRYPOINT ["/aiplex-egress-extproc"]

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

ARG VERSION=""
ARG REVISION=""

LABEL org.opencontainers.image.source="https://github.com/vamsiramakrishnan/aiplex"
LABEL org.opencontainers.image.version="${VERSION}"
LABEL org.opencontainers.image.revision="${REVISION}"
LABEL org.opencontainers.image.licenses="Apache-2.0"
LABEL org.opencontainers.image.title="aiplex-api"
LABEL org.opencontainers.image.description="API server for aiplex"

COPY --from=builder /aiplex-api /aiplex-api

USER 65532:65532

EXPOSE 8080
ENTRYPOINT ["/aiplex-api"]
