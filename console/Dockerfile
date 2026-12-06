# Build from the repository root so console can resolve file:../sdk/typescript:
#   docker build -f console/Dockerfile .
FROM node:22-alpine AS builder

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
FROM nginxinc/nginx-unprivileged:1.27-alpine
COPY --from=builder /src/console/built /usr/share/nginx/html
COPY console/nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 8080
CMD ["nginx", "-g", "daemon off;"]
