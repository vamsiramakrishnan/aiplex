# Build from the repository root so console can resolve file:../sdk/typescript:
#   docker build -f console/Dockerfile .
FROM node:26-alpine@sha256:5f34ae846dc28d3666d2929d94301a3cf79ca946c36f467525ee869dfb171e33 AS builder

WORKDIR /src/sdk/typescript
COPY sdk/typescript/package.json sdk/typescript/package-lock.json* ./
COPY sdk/typescript/scripts/package.json ./scripts/
RUN npm ci --ignore-scripts
COPY sdk/typescript/ ./
RUN npm run build

WORKDIR /src/console
COPY console/package.json console/package-lock.json* ./
COPY console/scripts/package.json ./scripts/
RUN npm ci --ignore-scripts
COPY console/ ./
RUN npm run build

# Unprivileged nginx: runs as uid 101, keeps its pid and temp files under
# /tmp, and listens on 8080, so the pod can run as non-root with a read-only
# root filesystem and no capabilities (deploy/helm templates/console.yaml).
FROM nginxinc/nginx-unprivileged:1.31-alpine@sha256:b5047b9b76845eac124358373c6852377c52e4b05834a47647e955dd91cb8f1e
COPY --from=builder /src/console/built /usr/share/nginx/html
COPY console/nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
CMD ["nginx", "-g", "daemon off;"]
