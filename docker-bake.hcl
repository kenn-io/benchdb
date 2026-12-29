# Release automation sets these variables and builds the oci-amd64 and
# oci-arm64 targets. Keep their names.
variable "VERSION" { default = "" }
variable "OCI_VERSION" { default = "dev" }
variable "REVISION" { default = "" }
variable "BUILD_DATE" { default = "" }
variable "OCI_OUTPUT_DIR" { default = "./dist" }

target "image" {
  context    = "."
  dockerfile = "Dockerfile.server"
  args = {
    BENCHDB_VERSION    = VERSION
    BENCHDB_REVISION   = REVISION
    BENCHDB_BUILD_DATE = BUILD_DATE
  }
  labels = {
    "org.opencontainers.image.created"  = BUILD_DATE
    "org.opencontainers.image.revision" = REVISION
    "org.opencontainers.image.source"   = "https://github.com/kenn-io/benchdb"
    "org.opencontainers.image.version"  = OCI_VERSION
  }
}

target "oci" {
  name     = "oci-${arch}"
  inherits = ["image"]
  matrix = {
    arch = ["amd64", "arm64"]
  }
  platforms = ["linux/${arch}"]
  output = [{
    type             = "oci"
    dest             = "${OCI_OUTPUT_DIR}/${arch}.oci.tar"
    "oci-mediatypes" = true
  }]
}

target "extension-check" {
  inherits  = ["image"]
  target    = "extension-check"
  platforms = ["linux/amd64", "linux/arm64"]
  output    = ["type=cacheonly"]
}
