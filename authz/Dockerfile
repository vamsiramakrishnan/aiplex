FROM rust:1.99.1-alpine@sha256:44819b27be4c97b0e4d7203bd2e02c4820f97700211b6a37fb4c246a2de59383 AS builder
WORKDIR /app
RUN apk add --no-cache musl-dev
COPY Cargo.toml Cargo.lock ./
COPY src/ src/
RUN cargo build --release --locked

FROM alpine:3.20@sha256:d9e853e87e55526f6b2917df91a2115c36dd7c696a35be12163d44e6e2a4b6bc
RUN apk add --no-cache ca-certificates
COPY --from=builder /app/target/release/aiplex-authz /usr/local/bin/
EXPOSE 9191
ENV PORT=9191
# 65534 is nobody:nobody in Alpine; numeric so runAsNonRoot can verify it (the chart sets the same IDs).
USER 65534:65534
ENTRYPOINT ["aiplex-authz"]
