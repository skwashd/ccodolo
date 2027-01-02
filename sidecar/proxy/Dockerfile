# The proxy sidecar: ccodolo-proxy, which runs iron-proxy and the decision service,
# and ccodolo-agent, which a launch copies into the project image with
# `run --entrypoint /ccodolo-agent <image> export`.
#
# iron-proxy and its CA bundle come out of the official image, named by digest
# and not by a tag, which can be moved. internal/ironpin holds the digest, and a
# test checks that this file agrees. The build context is made by
# scripts/build-sidecars.sh: the static Linux programs, the licence of iron-proxy
# (Apache 2.0, which the image has to carry), and run-ccodolo, an empty
# directory with mode 0700 that becomes the tmpfs mount point and the place of
# the sockets. A scratch image has no directories without a copy.
#
# The user is not root. To open ports 53, 80 and 443, the runtime has to allow
# it: on Docker, net.ipv4.ip_unprivileged_port_start=0 (the default of a
# container that has a network of its own, and set again on the command line
# of the launch). See docs/development/network-controls.md.
FROM docker.io/ironsh/iron-proxy@sha256:f27364d022e255a3454f997679f1d8a0eb103eeac56bd58735e20a46ac9488fe AS iron

FROM scratch
COPY --from=iron --chmod=0755 /usr/local/bin/iron-proxy /usr/local/bin/iron-proxy
COPY --from=iron --chmod=0644 /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --chmod=0644 LICENSE.iron-proxy /licenses/iron-proxy/LICENSE
COPY --chmod=0755 ccodolo-agent /ccodolo-agent
COPY --chmod=0755 ccodolo-proxy /usr/local/bin/ccodolo-proxy
COPY --chown=65532:65532 run-ccodolo /run/ccodolo
USER 65532:65532
LABEL ccodolo.interface="1"
EXPOSE 53/udp 80 443 7000 7001
ENTRYPOINT ["/usr/local/bin/ccodolo-proxy", "serve"]
