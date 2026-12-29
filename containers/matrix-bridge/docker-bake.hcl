target "_ci" {}

variable "APP" {
  default = "matrix-bridge"
}

// Bump when the bridge changes; published as the image tag.
variable "VERSION" {
  default = "1.0.0"
}

group "default" {
  targets = ["image-local"]
}

target "image" {
  inherits = ["_ci"]
  args = {
    VERSION = "${VERSION}"
  }
}

target "image-local" {
  inherits = ["image"]
  output   = ["type=docker"]
  tags     = ["${APP}:${VERSION}"]
}
