target "_ci" {}

variable "APP" {
  default = "stash-face-helper"
}

variable "VERSION" {
  // renovate: datasource=git-refs depName=https://github.com/OpenSourceLuffy/stash-plugins
  default = "790179218f06cc6b529037d2f87d64ea491359c1"
}

variable "CLIP_VERSION" {
  // renovate: datasource=git-refs depName=https://huggingface.co/Xenova/clip-vit-base-patch32
  default = "6b7c523703ae26e39be4b03774966f8571c7f523"
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["_ci"]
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
