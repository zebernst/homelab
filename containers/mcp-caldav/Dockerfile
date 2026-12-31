# syntax=docker/dockerfile:1
# An MCP server for the calendars of one CalDAV account, built on python-caldav
FROM python:3.13-slim
COPY --from=ghcr.io/astral-sh/uv:0.11 /uv /usr/local/bin/uv

ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1 \
    UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    PATH=/opt/venv/bin:$PATH \
    HOST=0.0.0.0 \
    PORT=3002

RUN --mount=type=bind,source=pyproject.toml,target=/project/pyproject.toml \
    --mount=type=bind,source=uv.lock,target=/project/uv.lock \
    uv sync --project /project --frozen --no-cache --no-dev

COPY series.py server.py /app/

USER 568
EXPOSE 3002
ENTRYPOINT ["python", "/app/server.py"]
