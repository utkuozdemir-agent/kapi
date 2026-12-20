package portalapi

import _ "embed"

//go:generate go tool oapi-codegen -config oapi-codegen.yaml openapi.yaml

// Spec is the OpenAPI document of the member portal API.
//
//go:embed openapi.yaml
var Spec []byte
