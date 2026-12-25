# navidrome-spool's image: the static binary, yt-dlp (its zipapp, run by Python), deno for
# YouTube's JavaScript challenges and ffmpeg for yt-dlp's audio extraction. Every download is
# pinned and checked against its published checksum; Renovate raises the pins.

FROM docker.io/library/golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /navidrome-spool ./cmd/navidrome-spool

FROM docker.io/library/python:3.15.3-slim-trixie@sha256:614f36057c9e5cc2d5e0f537d9e6986170e27bc010d05aefe969ab3e11da9f5f
# apt without a terminal: no debconf front end to try first (a build argument, not in the image).
ARG DEBIAN_FRONTEND=noninteractive
# renovate: datasource=github-releases depName=yt-dlp/yt-dlp versioning=loose
ARG YTDLP_VERSION=2026.12.12
ARG YTDLP_SHA256=64dc23fcd1838b1c085d20b4e60c63add7d8847f93348f58f28dc91ddf9a07cf
# renovate: datasource=github-releases depName=denoland/deno
ARG DENO_VERSION=v2.9.10
ARG DENO_AMD64_SHA256=96d071a7efe3104f3aab665ea4cfd7be8268a9b0e1ecdb4648b0108da91dd909
ARG DENO_ARM64_SHA256=038787cef2029b4c8260abfea17bbfd7b7af2d62e023d4d629d0006848c36df1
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
