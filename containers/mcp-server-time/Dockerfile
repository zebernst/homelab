# syntax=docker/dockerfile:1
# The official MCP time server: https://github.com/modelcontextprotocol/servers/tree/main/src/time
# Its image on Docker Hub (mcp/time) is older than the HTTP transport.
FROM python:3.15-slim
COPY --from=ghcr.io/astral-sh/uv:0.11 /uv /usr/local/bin/uv

ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    PATH=/opt/venv/bin:$PATH \
    HOST=0.0.0.0 \
    PORT=3001

RUN --mount=type=bind,source=pyproject.toml,target=/project/pyproject.toml \
    --mount=type=bind,source=uv.lock,target=/project/uv.lock \
    uv sync --project /project --frozen --no-cache

USER 568
EXPOSE 3001
ENTRYPOINT ["mcp-server-time"]
CMD ["--transport=streamable-http"]
