# Build from the repository root so console can resolve file:../sdk/typescript:
#   docker build -f console/Dockerfile .
FROM node:22-alpine@sha256:4e5e4d771c83a7427bf92fa7706b43a3bb0e0374ff2583319a4af2e46e05e694 AS builder

WORKDIR /src/sdk/typescript
COPY sdk/typescript/package.json sdk/typescript/package-lock.json* ./
RUN npm ci --ignore-scripts
COPY sdk/typescript/ ./
RUN npm run build

WORKDIR /src/console
COPY console/package.json console/package-lock.json* ./
RUN npm ci --ignore-scripts
COPY console/ ./
RUN npm run build

# Unprivileged nginx: runs as uid 101, keeps its pid and temp files under
# /tmp, and listens on 8080, so the pod can run as non-root with a read-only
# root filesystem and no capabilities (deploy/helm templates/console.yaml).
FROM nginxinc/nginx-unprivileged:1.27-alpine@sha256:65e3e85dbaed8ba248841d9d58a899b6197106c23cb0ff1a132b7bfe0547e4c0
COPY --from=builder /src/console/built /usr/share/nginx/html
COPY console/nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
CMD ["nginx", "-g", "daemon off;"]
