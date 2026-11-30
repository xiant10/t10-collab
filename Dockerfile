# syntax=docker/dockerfile:1

# The build stage runs on the builder's own platform and Go cross-compiles for the
# target, so an arm64 image doesn't compile under emulation.
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
COPY third_party/t10-modkit ./third_party/t10-modkit
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-s -w -X main.version=${VERSION}" -o /out/t10-collab ./cmd/t10-collab

FROM alpine:3.21

RUN apk add --no-cache ca-certificates

COPY --from=build /out/t10-collab /usr/local/bin/

USER 65534:65534

EXPOSE 18040

ENTRYPOINT ["/usr/local/bin/t10-collab"]
