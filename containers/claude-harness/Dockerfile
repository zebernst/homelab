# syntax=docker/dockerfile:1
# kagent's Claude harness, signed in with a Claude subscription instead of an API key.
# Keep the tag equal to the kagent chart version (kubernetes/apps/kagent/kagent).
FROM ghcr.io/kagent-dev/kagent/claude-harness:1.1.1@sha256:3a0ef45ebf6bff25b39f5463f106197b6ce9fac19a9371450b7c19b02d76ec9c

# /usr/local/sbin comes before /usr/local/bin on PATH, so kagent finds the wrapper.
# Claude Code itself is unchanged.
COPY --chmod=0755 claude /usr/local/sbin/claude

RUN [ "$(command -v claude)" = /usr/local/sbin/claude ] && claude --version
