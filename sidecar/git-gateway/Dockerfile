# The git gateway sidecar. For now it holds only ccodolo-agent, which a launch
# copies into the project image with `run --entrypoint /ccodolo-agent <image> export`.
# The build context is made by scripts/build-sidecars.sh: it holds the static
# Linux programs that the image carries, built for the host's architecture.
FROM scratch
COPY --chmod=0755 ccodolo-agent /ccodolo-agent
USER 65532:65532
LABEL ccodolo.interface="1"
ENTRYPOINT ["/ccodolo-agent"]
