# The image of isle sandboxes that run hosted plugins: Bun and berth's
# plugin host, and nothing else. It holds no secret: each call's package,
# credentials and arguments come from berth's cell API with a one-time
# ticket. Build it from the berth directory:
#
#	docker build -f deploy/host.Dockerfile -t berth-host:dev .
#
# Pin the Bun image by digest where it is pushed.
FROM oven/bun:1.3-slim

COPY internal/adapter/hosted/host.mjs /opt/berth/host.mjs
RUN mkdir -p /work && chown bun:bun /work
USER bun
WORKDIR /work
ENV NODE_ENV=production
