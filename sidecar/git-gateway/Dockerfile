# The git gateway sidecar: ccodolo-git-gateway, and ccodolo-agent, which a launch
# copies into the project image with `run --entrypoint /ccodolo-agent <image> export`.
# The build context is made by `scripts/build-sidecars.sh`: it holds the static
# Linux programs that the image carries in bin/<arch>, one directory for each
# architecture that is built, and run-ccodolo, an empty directory with mode 0700.
# BuildKit sets TARGETARCH, so one Dockerfile makes every platform. A scratch
# image has no directories, so the last COPY makes /run/ccodolo, owned by the
# user that the gateway runs as, for its control socket.
#
# The CA bundle is for `public = true`: the gateway asks a forge over https
# whether a repository is public. It comes from a pinned stage that only gives
# the file, and Dependabot (the docker ecosystem) keeps the digest current.
# Nothing runs in that stage.
FROM gcr.io/distroless/static-debian13:latest@sha256:4c2cd1dee442c9a99924a378c7c126fac8fef14771579ef567c3f2bdd7a5122a AS certs

FROM scratch
ARG TARGETARCH
COPY --from=certs /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --chmod=0755 bin/${TARGETARCH}/ccodolo-agent /ccodolo-agent
COPY --chmod=0755 bin/${TARGETARCH}/ccodolo-git-gateway /usr/local/bin/ccodolo-git-gateway
COPY --chown=65532:65532 run-ccodolo /run/ccodolo
USER 65532:65532
LABEL ccodolo.interface="1"
EXPOSE 2222 7000
ENTRYPOINT ["/usr/local/bin/ccodolo-git-gateway", "serve"]
