# Copyright (c) 2026 AccelByte Inc. All Rights Reserved.
# This program is made available under the terms of the MIT License.
#
# Build from the repo root:  docker build -f event-handler/Dockerfile -t gamesight-event-handler .
# The generated protobuf code is committed under event-handler/pkg/pb, so no protoc stage is needed.

FROM --platform=$BUILDPLATFORM golang:1.26 AS builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download
COPY pkg/ pkg/
COPY event-handler/ event-handler/
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o /out/event-handler ./event-handler

FROM public.ecr.aws/c0i0b4n8/accelbyte/base-images/alpine-3.23:1.0.3
# Pick up Alpine security fixes released after the base image was built.
RUN apk upgrade --no-cache
WORKDIR /app
COPY --from=builder /out/event-handler event-handler
# gRPC server
EXPOSE 6565
# Prometheus /metrics
EXPOSE 8080
CMD ["/app/event-handler"]
