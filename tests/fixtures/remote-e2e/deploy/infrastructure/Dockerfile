FROM busybox:1.37.0
COPY copy-readable.txt /copy-readable.txt
USER 65532:65532
CMD ["sh", "-c", "test -r /copy-readable.txt && exec sleep 3600"]
