# syntax=docker/dockerfile:1
# Replaces library copies of seeding torrent files with hard links (see relink.py).
FROM python:3.15.3-alpine3.25@sha256:13776e2caf0d34b5e76aedb7cec8682d4912b694e2cfda15ec7391124c1d211b

ENV PYTHONUNBUFFERED=1 \
    PYTHONDONTWRITEBYTECODE=1

COPY relink.py /app/relink.py

USER 568
ENTRYPOINT ["python3", "-I", "/app/relink.py"]
