# syntax=docker/dockerfile:1
# Replaces library copies of seeding torrent files with hard links (see relink.py).
FROM python:3.13.18-alpine3.25@sha256:87f4d9a392eadb3a39dc97fbed5a9cc78656c84b3d9b90661ec819ac16aa44c5

ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1

COPY relink.py /app/relink.py

USER 568
ENTRYPOINT ["python3", "-I", "/app/relink.py"]
