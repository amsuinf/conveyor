# One Dockerfile, both binaries. Pass --build-arg SERVICE=gateway or
# SERVICE=processor. They're near-identical Go builds, so duplicating the file
# would just be two things to keep in sync.
#
# Final image is distroless/static:nonroot: no shell, no package manager,
# basically nothing for an attacker to use, and it runs as a non-root UID out
# of the box. The binary is static (CGO off) so it doesn't need libc.

ARG GO_VERSION=1.25

FROM golang:${GO_VERSION}-alpine AS build
ARG SERVICE
WORKDIR /src

# Cache the module download layer separately from the source.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# -trimpath for reproducible builds, -ldflags to drop the symbol table/DWARF
# so the binary is smaller (and there's less to leak).
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" \
    -o /out/app ./cmd/${SERVICE}

FROM gcr.io/distroless/static:nonroot
WORKDIR /
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
