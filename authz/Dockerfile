FROM rust:1.100.1-alpine@sha256:68c96a48cf7f805dc474b7f73379b03b79753d9894bf35d2fbdfa5c59b06e8b0 AS builder
WORKDIR /app
# aws-lc-sys builds its native library on musl.
RUN apk add --no-cache build-base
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
