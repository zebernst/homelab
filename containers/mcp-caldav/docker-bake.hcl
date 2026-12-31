target "_ci" {}

variable "APP" {
  default = "mcp-caldav"
}

variable "VERSION" {
  // Our own code: raise this with every change to the server
  default = "0.2.0"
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
