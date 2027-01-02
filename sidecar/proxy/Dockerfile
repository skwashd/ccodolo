# The proxy sidecar: ccodolo-proxy, which runs iron-proxy and the decision service,
# and ccodolo-agent, which a launch copies into the project image with
# `run --entrypoint /ccodolo-agent <image> export`.
#
# iron-proxy and its CA bundle come out of the official image, named by digest
# and not by a tag, which can be moved. The project (paradigmxyz/iron-proxy on
# GitHub) still publishes the image on Docker Hub as ironsh/iron-proxy, so the
# name below is right. internal/ironpin holds the digest, and a
# test checks that this file agrees. The build context is made by
# scripts/build-sidecars.sh: the static Linux programs in bin/<arch>, one directory for each architecture that is built (BuildKit sets TARGETARCH), the licence of iron-proxy
# (Apache 2.0, which the image has to carry), and run-ccodolo, an empty
# directory with mode 0700 that becomes the tmpfs mount point and the place of
# the sockets. A scratch image has no directories without a copy.
#
# The user is not root. To open ports 53, 80 and 443, the runtime has to allow
# it. On Docker that is net.ipv4.ip_unprivileged_port_start=0 (the default of a
# container that has a network of its own, and set again on the command line
# of the launch). Apple's runtime has no such setting, so ccodolo-proxy carries
# the file capability cap_net_bind_service=p, which the kernel puts in its
# permitted set there. ccodolo-proxy raises it for its own ports 80 and 443, and
# hands it to iron-proxy, its child, for port 53. The capability has no effective
# flag: with one, the kernel refuses to start the program where the capability
# is dropped, which is every launch on Docker. Without it the program starts
# there with nothing, as before. See docs/development/network-controls.md.
FROM docker.io/ironsh/iron-proxy@sha256:f27364d022e255a3454f997679f1d8a0eb103eeac56bd58735e20a46ac9488fe AS iron

# The stage that puts the capability on ccodolo-proxy. A scratch image has no
# setcap, so ccodolo-proxy does it. This stage runs on the platform of the
# build, because a build for two platforms has no emulation: the program that
# runs is the one for the build's architecture (BuildKit sets BUILDARCH), and
# the file it marks, under /target, is the one for the target, from
# bin/$TARGETARCH. The context has bin/$BUILDARCH whenever the build's
# architecture is one of those being built.
#
# The base is the iron-proxy image and not scratch, and nothing of it is used.
# BuildKit gives a scratch stage the platform of the target whatever --platform
# says, so the step below ran the build's program as the target's (CI, the
# build for linux/arm64 on amd64: exit code 255 from the emulator). A stage
# with an image keeps the platform it names. The user is root for the step: it
# writes security.capability, and the image may name another user.
FROM --platform=$BUILDPLATFORM docker.io/ironsh/iron-proxy@sha256:f27364d022e255a3454f997679f1d8a0eb103eeac56bd58735e20a46ac9488fe AS caps
USER 0:0
ARG BUILDARCH
ARG TARGETARCH
COPY --chmod=0755 bin/${TARGETARCH}/ccodolo-proxy /target/ccodolo-proxy
COPY --chmod=0755 bin/${BUILDARCH}/ccodolo-proxy /ccodolo-proxy
RUN ["/ccodolo-proxy", "bind-capability", "/target/ccodolo-proxy"]

FROM scratch
ARG TARGETARCH
COPY --from=iron --chmod=0755 /usr/local/bin/iron-proxy /usr/local/bin/iron-proxy
# No --chmod and no --chown on this one: the mode is set in the stage above, and a change of
# owner takes a file's capabilities away.
COPY --from=caps /target/ccodolo-proxy /usr/local/bin/ccodolo-proxy
# No --chmod on these two: BuildKit gives the mode to the directories it makes for the
# destination as well, and /etc with mode 0644 cannot be entered by the user below. Docker
# puts /etc/resolv.conf and /etc/hosts there, so no name could be looked up.
COPY --from=iron /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY LICENSE.iron-proxy /licenses/iron-proxy/LICENSE
COPY --chmod=0755 bin/${TARGETARCH}/ccodolo-agent /ccodolo-agent
COPY --chown=65532:65532 run-ccodolo /run/ccodolo
USER 65532:65532
LABEL ccodolo.interface="1"
EXPOSE 53/udp 80 443 7000 7001
ENTRYPOINT ["/usr/local/bin/ccodolo-proxy", "serve"]
