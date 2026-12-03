# The service of the e2e test (make e2e): busybox httpd answering its
# version on port 3000. It takes 4s to start, as a real service takes a
# while, so a rollout that does not wait for the new containers to become
# healthy leaves a gap the test sees. Until then the failing healthcheck
# does not count (start period). The target "unhealthy" has a healthcheck
# that always fails.
FROM busybox:1.37 AS app
ARG VERSION
ARG REVISION=e2e
LABEL org.opencontainers.image.revision=$REVISION
RUN mkdir -p /www && echo "$VERSION" > /www/index.html
EXPOSE 3000
HEALTHCHECK --interval=1s --timeout=1s --retries=1 --start-period=15s --start-interval=1s CMD test ! -e /tmp/drain && wget -qO- http://127.0.0.1:3000/ >/dev/null
CMD sleep 4 && exec httpd -f -p 3000 -h /www

FROM app AS unhealthy
HEALTHCHECK --interval=1s --timeout=1s --retries=1 --start-period=15s --start-interval=1s CMD false
