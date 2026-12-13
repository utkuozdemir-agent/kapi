# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27 AS builder

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/kapi ./cmd/kapi

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/kapi /usr/local/bin/kapi

EXPOSE 8080 9090
ENTRYPOINT ["/usr/local/bin/kapi"]
