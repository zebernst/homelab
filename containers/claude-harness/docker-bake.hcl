target "_ci" {}

variable "APP" {
  default = "claude-harness"
}

variable "BASE" {
  // renovate: datasource=docker depName=ghcr.io/kagent-dev/kagent/claude-harness
  default = "1.1.1@sha256:3a0ef45ebf6bff25b39f5463f106197b6ce9fac19a9371450b7c19b02d76ec9c"
}

// kagent's version, published as the image tag.
variable "VERSION" {
  default = element(split("@", BASE), 0)
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["_ci"]
  args = {
    BASE    = "${BASE}"
    VERSION = "${VERSION}"
  }
}

target "image-local" {
  inherits = ["image"]
  output   = ["type=docker"]
  tags     = ["${APP}:${VERSION}"]
}
