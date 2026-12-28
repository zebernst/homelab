# syntax=docker/dockerfile:1
# kagent's Claude harness, signed in with a Claude subscription instead of an API key.

# kagent's version and digest, set in docker-bake.hcl
ARG BASE
FROM ghcr.io/kagent-dev/kagent/claude-harness:${BASE}

# /usr/local/sbin comes before /usr/local/bin on PATH, so kagent finds the wrapper.
# Claude Code itself is unchanged.
COPY --chmod=0755 claude /usr/local/sbin/claude

RUN [ "$(command -v claude)" = /usr/local/sbin/claude ] && claude --version
