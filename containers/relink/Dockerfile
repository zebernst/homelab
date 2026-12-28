# syntax=docker/dockerfile:1
# Replaces library copies of seeding torrent files with hard links (see relink.py).
FROM python:3.13.18-alpine3.25@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e

ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1

COPY relink.py /app/relink.py

USER 568
ENTRYPOINT ["python3", "-I", "/app/relink.py"]
