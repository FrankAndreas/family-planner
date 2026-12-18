# Stage 1: build the binary (cgo, for SQLite)
FROM golang:1.27.5-trixie AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /planner ./cmd/planner

# Stage 2: the binary on a small glibc base (the SQLite driver is cgo); ca-certificates for the calendars' https
FROM debian:trixie-slim

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/*

# Non-root user (999:999) and the database folder mounted as a volume: DATABASE_URL's ./data resolves from the working
# directory. Compose can run the container as another user instead (PUID/PGID, see README_DOCKER.md).
RUN groupadd -r -g 999 appgroup && useradd -r -u 999 -g appgroup appuser && \
    mkdir -p /app/data && chown appuser:appgroup /app/data

COPY --from=build /planner /usr/local/bin/planner

WORKDIR /app
USER appuser

# glibc opens an arena per thread and keeps what a large feed used there; two are enough for one SQLite connection
# (internal/memtrim gives the rest back a second after a sync)
ENV MALLOC_ARENA_MAX=2

EXPOSE 8000

# No HEALTHCHECK here: compose decides ("planner healthcheck" answers it)
ENTRYPOINT ["planner"]
CMD ["serve"]
