// Package images carries the Containerfiles the harness ships, so the installed binary can
// build them without the source tree.
package images

import _ "embed"

// BaseContainerfile is images/base/Containerfile: the base image of the sandbox.
//
//go:embed base/Containerfile
var BaseContainerfile []byte
