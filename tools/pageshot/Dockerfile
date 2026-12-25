# The optional page picture browser service; see docs/page-pictures.md.
# Build from the repository root: docker build -f tools/pageshot/Dockerfile .
ARG NODE_IMAGE=docker.io/library/node:26.15.0-bookworm-slim@sha256:4a5807762790d6e489c993634938788d597859e636be4c5219f4f3690119ba2f

FROM ${NODE_IMAGE} AS packages
WORKDIR /src/webapp
COPY webapp/package.json webapp/package-lock.json ./
# The lockfile pins every byte; only the browser driver and the font are kept.
RUN npm ci --ignore-scripts --no-audit --no-fund \
    && mkdir -p /out/@playwright /out/@fontsource-variable/inter/files \
    && cp -r node_modules/@playwright/test /out/@playwright/ \
    && cp -r node_modules/playwright node_modules/playwright-core /out/ \
    && cp node_modules/@fontsource-variable/inter/LICENSE /out/@fontsource-variable/inter/ \
    && cp node_modules/@fontsource-variable/inter/files/inter-latin-wght-normal.woff2 /out/@fontsource-variable/inter/files/

FROM ${NODE_IMAGE}
ENV PLAYWRIGHT_BROWSERS_PATH=/opt/browsers HOME=/tmp
COPY --from=packages /out/ /app/webapp/node_modules/
RUN node /app/webapp/node_modules/playwright/cli.js install --with-deps --only-shell chromium \
    && apt-get install -y --no-install-recommends iproute2 tini \
    && rm -rf /var/lib/apt/lists/* /opt/browsers/ffmpeg-* /usr/local/lib/node_modules /root/.npm
COPY tools/pageshot/capture.mjs tools/pageshot/service.mjs tools/pageshot/only-firecontroller.sh /app/tools/pageshot/
COPY LICENSE NOTICE /usr/share/doc/firecontroller/
USER 65532:65532
EXPOSE 8090
ENV FC_PAGE_PICTURE_HOST=0.0.0.0
# The browser leaves helper processes behind; tini, as process 1, clears them.
ENTRYPOINT ["tini", "--"]
CMD ["node", "/app/tools/pageshot/service.mjs"]
