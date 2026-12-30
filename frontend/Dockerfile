ARG NODE_IMAGE=node:22-alpine@sha256:2dcba0c1231f6aeb65339ab6c76a46f4c1e5f697de5a48243abdcbf50edbc498
ARG NGINX_IMAGE=nginx:1.30-alpine-slim@sha256:2192246648c6f5e77d39051cc572201eca0eb006a4bad0347eeab4768415b682

FROM ${NODE_IMAGE} AS build
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY . .
RUN npm run build && find dist/assets -name '*.js' -o -name '*.css' | xargs gzip -9 -k

# nginx as uid 101 on 8080: no root, no privileged port.
FROM ${NGINX_IMAGE}
# Security fixes released after the pinned base image.
RUN apk upgrade --no-cache
# The official image starts as root and writes under /run and /var/cache. This
# one is uid 101 with a read-only root: the pid and temp files go to /tmp.
RUN sed -i -e '/^user /d' -e 's|^pid .*|pid /tmp/nginx.pid;|' \
    -e 's|^http {|http {\n    client_body_temp_path /tmp/client_temp;\n    proxy_temp_path /tmp/proxy_temp;\n    fastcgi_temp_path /tmp/fastcgi_temp;\n    uwsgi_temp_path /tmp/uwsgi_temp;\n    scgi_temp_path /tmp/scgi_temp;|' \
    /etc/nginx/nginx.conf
COPY --from=build /app/dist /usr/share/nginx/html/hsa
COPY nginx.conf /etc/nginx/conf.d/default.conf
COPY security-headers.conf /etc/nginx/snippets/security-headers.conf
ARG VERSION=dev
ENV APP_VERSION=${VERSION}
EXPOSE 8080
USER 101
