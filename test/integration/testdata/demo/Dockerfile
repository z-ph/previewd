FROM busybox:1.37
COPY index.html /www/index.html
CMD ["httpd", "-f", "-p", "8080", "-h", "/www"]
RUN echo "cause: @nobody /var/lib/previewd/x" && false
