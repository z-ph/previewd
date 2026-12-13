FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG GOPROXY=https://proxy.golang.org,direct
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd cmd
COPY internal internal
ARG VERSION=dev TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /previewd ./cmd/previewd

# previewd drives the docker CLI with its compose and buildx plugins. iptables
# is for the guard service, see deploy/guard.sh.
FROM docker:29-cli
RUN apk add --no-cache iptables iptables-legacy
COPY --from=build /previewd /usr/local/bin/previewd
COPY deploy/guard.sh /usr/local/bin/previewd-guard
ENTRYPOINT ["previewd"]
CMD ["serve"]
