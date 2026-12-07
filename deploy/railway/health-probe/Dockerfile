# Railway userspace Tailscale probe for the Sandtrap health gateway (SB-145 / SB-143).
# Base image: official Tailscale image. v1.106.4 was the latest stable release
# and an existing Docker Hub tag when this file was written (2026-12-06).
# Re-check the tag and consider pinning a digest at rollout time.
FROM tailscale/tailscale:v1.106.4

# curl is used by probe.sh. The base image is Alpine (apk).
RUN apk add --no-cache curl

COPY probe.sh probe-negative.sh /usr/local/bin/
RUN chmod 0755 /usr/local/bin/probe.sh /usr/local/bin/probe-negative.sh

# No EXPOSE: the service has no inbound listener and gets no Railway public domain.
# The base image entrypoint (containerboot) is kept. It starts tailscaled in
# userspace mode and the loopback SOCKS5 listener from the TS_* variables.
