FROM golang:1.26.0-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/vibehosting .

FROM alpine:3.23
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 vibe && mkdir /data && chown vibe:vibe /data
COPY --from=build /out/vibehosting /usr/local/bin/vibehosting
USER 10001
ENV VIBE_DATA=/data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/vibehosting"]
