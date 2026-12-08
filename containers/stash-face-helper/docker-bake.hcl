target "docker-metadata-action" {}

variable "APP" {
  default = "stash-face-helper"
}

variable "VERSION" {
  // renovate: datasource=git-refs depName=https://github.com/OpenSourceLuffy/stash-plugins
  default = "f98b8c7a5a6fb66b1a0c01d6c551e3ceaa2e92ec"
}

variable "CLIP_VERSION" {
  // renovate: datasource=git-refs depName=https://huggingface.co/Xenova/clip-vit-base-patch32
  default = "6b7c523703ae26e39be4b03774966f8571c7f523"
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["docker-metadata-action"]
  args = {
    VERSION      = "${VERSION}"
    CLIP_VERSION = "${CLIP_VERSION}"
  }
}

target "image-local" {
  inherits = ["image"]
  output   = ["type=docker"]
  tags     = ["${APP}:${VERSION}"]
}
