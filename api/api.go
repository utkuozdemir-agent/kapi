// Package api holds the kapi Control API: its OpenAPI document and the server code generated from it.
package api

import _ "embed"

//go:generate go tool oapi-codegen -config oapi-codegen.yaml openapi.yaml

// Spec is the OpenAPI document of the Control API.
//
//go:embed openapi.yaml
var Spec []byte
