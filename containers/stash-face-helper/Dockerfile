# syntax=docker/dockerfile:1
# Face helper for the Better Organizing AI Add-on (Stash plugin):
# https://github.com/OpenSourceLuffy/stash-plugins/tree/main/plugins/BetterTaggingAI
# Upstream ships no image, only host setup scripts; this does the same steps at build time.
FROM python:3.13-slim
COPY --from=ghcr.io/astral-sh/uv:0.11 /uv /usr/local/bin/uv

# VERSION is the pinned plugin commit; the Build Containers workflow also publishes it as an image tag
# renovate: datasource=git-refs depName=https://github.com/OpenSourceLuffy/stash-plugins
ARG VERSION=f98b8c7a5a6fb66b1a0c01d6c551e3ceaa2e92ec
ARG CLIP_URL=https://huggingface.co/Xenova/clip-vit-base-patch32/resolve/main

ENV PYTHONUNBUFFERED=1 \
    UV_COMPILE_BYTECODE=1 \
    UV_LINK_MODE=copy \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    PATH=/opt/venv/bin:$PATH \
    FACE_HELPER_HOST=0.0.0.0 \
    FACE_HELPER_PORT=11535

RUN <<EOF
set -eux
apt-get update
apt-get install -y --no-install-recommends curl ca-certificates
rm -rf /var/lib/apt/lists/*
EOF

RUN --mount=type=bind,source=pyproject.toml,target=/project/pyproject.toml \
    --mount=type=bind,source=uv.lock,target=/project/uv.lock \
    <<EOF
set -eux
cd /project
uv sync --frozen --no-install-project
EOF

WORKDIR /app
RUN <<EOF
set -eux
curl -sSLf "https://codeload.github.com/OpenSourceLuffy/stash-plugins/tar.gz/${VERSION}" \
  | tar -xz --strip-components=4 "stash-plugins-${VERSION}/plugins/BetterTaggingAI/face-helper"
curl -sSLf -o models/clip_vit_b32_vision.onnx "${CLIP_URL}/onnx/vision_model.onnx"
curl -sSLf -o models/clip_vit_b32_text_quantized.onnx "${CLIP_URL}/onnx/text_model_quantized.onnx"
curl -sSLf -o models/clip_tokenizer.json "${CLIP_URL}/tokenizer.json"
(cd models && sha256sum -c SHA256SUMS)
EOF

USER 568
EXPOSE 11535
CMD ["python", "/app/face_helper.py"]
