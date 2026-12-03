# The base image of make e2e and make demo when busybox:1.37 is not
# present: FROM scratch, with the host's busybox (statically linked) as
# /bin/busybox and its applets as links in /bin. The build context is a
# directory that holds a copy of that busybox; nothing is pulled.
FROM scratch
COPY busybox /bin/busybox
RUN ["/bin/busybox", "sh", "-c", "/bin/busybox mkdir -p /tmp && /bin/busybox chmod 1777 /tmp && /bin/busybox --install -s /bin"]
ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
CMD ["sh"]
