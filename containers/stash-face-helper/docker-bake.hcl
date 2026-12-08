target "docker-metadata-action" {}

variable "APP" {
  default = "stash-face-helper"
}

variable "VERSION" {
  // renovate: datasource=git-refs depName=https://github.com/OpenSourceLuffy/stash-plugins
  default = "f98b8c7a5a6fb66b1a0c01d6c551e3ceaa2e92ec"
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["docker-metadata-action"]
  args = {
    VERSION = "${VERSION}"
  }
}

target "image-local" {
  inherits = ["image"]
  output   = ["type=docker"]
  tags     = ["${APP}:${VERSION}"]
}
