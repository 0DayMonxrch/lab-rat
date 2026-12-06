# Build: docker build --build-arg VERSION=v1 -t lab-rat:v1 .
FROM golang:1.27.4-bookworm AS builder

WORKDIR /src
ENV CGO_ENABLED=0

COPY go.mod ./
COPY cmd/ ./cmd/

ARG VERSION
RUN echo "$VERSION" | grep -Eq '^[A-Za-z0-9._-]{1,32}$' \
    || { echo "ERROR: --build-arg VERSION required, must match [A-Za-z0-9._-]{1,32}" >&2; exit 1; }

RUN --mount=type=cache,target=/root/.cache/go-build \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/ ./cmd/...

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/lab-rat /out/loadgen /

USER 65532:65532

EXPOSE 8080
ENTRYPOINT ["/lab-rat"]
