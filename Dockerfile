# syntax=docker/dockerfile:1

# CI builds the program, so the image only needs to run it
FROM alpine:3.25

WORKDIR /app

RUN apk add --no-cache qpdf

COPY import-service /app/service
COPY config /app/config
COPY assets /app/assets
RUN chmod +x /app/service

ENV SR_IMPORT_PORT=8080

RUN apk add --no-cache ca-certificates tzdata
RUN ln -s /usr/share/zoneinfo/Europe/Berlin /etc/localtime

EXPOSE 8080

ENTRYPOINT [ "./service" ]
