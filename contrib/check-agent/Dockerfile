# The reference check agent. Build from the repository root:
#
#   docker build -f contrib/check-agent/Dockerfile -t check-agent .
FROM golang:1.27.5-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY contrib/check-agent ./contrib/check-agent
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/check-agent ./contrib/check-agent

FROM debian:bookworm-slim
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates git \
	&& rm -rf /var/lib/apt/lists/* \
	&& useradd --system --uid 10001 --create-home agent
COPY --from=build /out/check-agent /usr/local/bin/check-agent
USER agent
ENV CHECK_AGENT_LISTEN=:8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/check-agent"]
