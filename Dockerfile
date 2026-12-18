# One image with all five programs; each Deployment or Job picks one.
FROM --platform=$BUILDPLATFORM golang:1.26.11 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
# The release tag (v0.3.1), or a development label; programs report it when they start.
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X github.com/dhawalhost/hci/internal/version.Version=${VERSION}" -o /out/ ./cmd/api ./cmd/worker ./cmd/blog ./cmd/admin ./cmd/migrate

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/api /out/worker /out/blog /out/admin /out/migrate /
USER 65532:65532
ENTRYPOINT ["/blog"]
