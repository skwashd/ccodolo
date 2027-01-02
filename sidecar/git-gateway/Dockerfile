# The git gateway sidecar: ccodolo-git-gateway, and ccodolo-agent, which a launch
# copies into the project image with `run --entrypoint /ccodolo-agent <image> export`.
# The build context is made by scripts/build-sidecars.sh: it holds the static
# Linux programs that the image carries, built for the host's architecture, and
# run-ccodolo, an empty directory with mode 0700. A scratch image has no
# directories, so the copy below is what makes /run/ccodolo, owned by the user
# that the gateway runs as, for its control socket.
#
# There is no CA bundle: no base image is pinned for one. The check that
# public = true needs reaches https hosts, so it fails closed here.
FROM scratch
COPY --chmod=0755 ccodolo-agent /ccodolo-agent
COPY --chmod=0755 ccodolo-git-gateway /usr/local/bin/ccodolo-git-gateway
COPY --chown=65532:65532 run-ccodolo /run/ccodolo
USER 65532:65532
LABEL ccodolo.interface="1"
EXPOSE 2222 7000
ENTRYPOINT ["/usr/local/bin/ccodolo-git-gateway", "serve"]
