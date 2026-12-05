FROM scratch
COPY server /server
COPY client /client
COPY --chown=65534:65534 server.crt server.key /
USER 65534:65534
ENTRYPOINT ["/server"]
