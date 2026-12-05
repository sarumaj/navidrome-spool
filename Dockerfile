# navidrome-spool's image: the static binary, yt-dlp (its zipapp, run by Python), deno for
# YouTube's JavaScript challenges and ffmpeg for yt-dlp's audio extraction. Every download is
# pinned and checked against its published checksum; Renovate raises the pins.

FROM docker.io/library/golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /navidrome-spool ./cmd/navidrome-spool

FROM docker.io/library/python:3.14.10-slim-trixie@sha256:f57c4c23b985d95deea5bc5249e2f9c8a512b4cc9d5d3fd31900cbd2f5f0a604
# apt without a terminal: no debconf front end to try first (a build argument, not in the image).
ARG DEBIAN_FRONTEND=noninteractive
# renovate: datasource=github-releases depName=yt-dlp/yt-dlp versioning=loose
ARG YTDLP_VERSION=2026.11.23
ARG YTDLP_SHA256=e8665ed64d6b9172773e812f891fb707a0cb1ee8d9ef4fc1acb00cabee4c5256
# renovate: datasource=github-releases depName=denoland/deno
ARG DENO_VERSION=v2.9.8
ARG DENO_AMD64_SHA256=e890975bc2549807bbcc0b584ffafda72cc7c93349dd99c80483dd784f6c4609
ARG DENO_ARM64_SHA256=d49596c20b9788cf8f5d8ddf644103d4bde56ed239753f0bdb92ba9361d51905
COPY docker/requirements.txt /tmp/requirements.txt
RUN set -eux; \
    apt-get update; \
    apt-get install -y --no-install-recommends ffmpeg ca-certificates curl unzip; \
    rm -rf /var/lib/apt/lists/*; \
    pip install --no-cache-dir --root-user-action=ignore -r /tmp/requirements.txt; \
    rm /tmp/requirements.txt; \
    curl -fsSL -o /usr/local/bin/yt-dlp "https://github.com/yt-dlp/yt-dlp/releases/download/${YTDLP_VERSION}/yt-dlp"; \
    echo "${YTDLP_SHA256}  /usr/local/bin/yt-dlp" | sha256sum -c -; \
    chmod 0755 /usr/local/bin/yt-dlp; \
    case "$(dpkg --print-architecture)" in \
      amd64) arch=x86_64; sum="${DENO_AMD64_SHA256}" ;; \
      arm64) arch=aarch64; sum="${DENO_ARM64_SHA256}" ;; \
      *) echo "no deno for this architecture" >&2; exit 1 ;; \
    esac; \
    curl -fsSL -o /tmp/deno.zip "https://github.com/denoland/deno/releases/download/${DENO_VERSION}/deno-${arch}-unknown-linux-gnu.zip"; \
    echo "${sum}  /tmp/deno.zip" | sha256sum -c -; \
    unzip -q /tmp/deno.zip -d /usr/local/bin; \
    rm /tmp/deno.zip; \
    apt-get purge -y --auto-remove curl unzip; \
    useradd --system --uid 10070 --home-dir /var/lib/navidrome-spool --shell /usr/sbin/nologin spool; \
    install -d -o spool -g spool /var/lib/navidrome-spool
COPY --from=build /navidrome-spool /usr/local/bin/navidrome-spool
ENV DENO_DIR=/var/lib/navidrome-spool/.deno XDG_CACHE_HOME=/var/lib/navidrome-spool/.cache
USER spool
WORKDIR /var/lib/navidrome-spool
# The web UI listens where the configuration says (listen: host:port or unix:/path).
EXPOSE 8080
ENTRYPOINT ["navidrome-spool"]
CMD ["serve", "-config", "/etc/navidrome-spool/spool.yml"]
