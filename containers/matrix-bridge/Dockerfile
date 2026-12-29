# syntax=docker/dockerfile:1
# Matrix chat for one kagent agent (see main.go). The tests run against the same
# homeserver version as the cluster, so a failing test fails the build.
FROM docker.io/jevolk/tuwunel:v2.1.1@sha256:9f6c4e472b63fb0be4c81ad346c32cd596adc9a4370e7b455a7d4c481d869c42 AS tuwunel

FROM docker.io/library/golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY --from=tuwunel /usr/bin/tuwunel /usr/bin/tuwunel
RUN go vet ./... && TUWUNEL_BIN=/usr/bin/tuwunel go test -race ./...
# cgo is on because the SQLite driver needs it
RUN go build -trimpath -ldflags="-s -w" -o /matrix-bridge .

FROM gcr.io/distroless/base-debian13:nonroot@sha256:90ec1ffea069bc956aefca8e868eaf22db7126950e25fc63913c07a5c518ec75
COPY --from=build /matrix-bridge /matrix-bridge
USER 568
ENTRYPOINT ["/matrix-bridge"]
