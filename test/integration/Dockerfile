# Test image for run.sh: the integration test binary plus the docker CLI
# (with the compose plugin) it drives.
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go test -c -tags integration -o /it.test ./test/integration

FROM docker:29-cli
COPY --from=build /it.test /usr/local/bin/it.test
COPY test/integration/testdata /testdata
ENTRYPOINT ["it.test", "-test.v", "-test.timeout=15m"]
