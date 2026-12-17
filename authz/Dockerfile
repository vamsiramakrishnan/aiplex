FROM rust:1.100.0-alpine@sha256:8d0e82abfdf9a38071e07cabc5afba4ddbe077631a80e4e742a760c38beadc33 AS builder
WORKDIR /app
RUN apk add --no-cache musl-dev
COPY Cargo.toml Cargo.lock ./
COPY src/ src/
RUN cargo build --release --locked

FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
RUN apk add --no-cache ca-certificates
COPY --from=builder /app/target/release/aiplex-authz /usr/local/bin/
EXPOSE 9191
ENV PORT=9191
# 65534 is nobody:nobody in Alpine; numeric so runAsNonRoot can verify it (the chart sets the same IDs).
USER 65534:65534
ENTRYPOINT ["aiplex-authz"]
