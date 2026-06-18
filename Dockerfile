# syntax=docker/dockerfile:1

FROM golang:1.24-bookworm AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -o /out/a3 ./cmd/a3 && \
	go build -o /out/a3-testecho ./cmd/a3-testecho

FROM node:24-bookworm-slim@sha256:2c87ef9bd3c6a3bd4b472b4bec2ce9d16354b0c574f736c476489d09f560a203 AS runtime

RUN apt-get update && \
	apt-get install -y --no-install-recommends \
		bash \
		ca-certificates \
		curl \
		gh \
		git \
		jq \
		openssh-client && \
	rm -rf /var/lib/apt/lists/*

RUN npm install --global \
		@anthropic-ai/claude-code \
		@openai/codex \
		@google/gemini-cli \
		@qwen-code/qwen-code \
		opencode-ai && \
	npm cache clean --force

COPY --from=build /out/a3 /usr/local/bin/a3
COPY --from=build /out/a3-testecho /usr/local/bin/a3-testecho

WORKDIR /workspace

CMD ["a3", "--help"]
