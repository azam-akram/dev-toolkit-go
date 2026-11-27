// Package docs embeds the OpenAPI contract and the Swagger UI page so the binary serves its own documentation.
package docs

import _ "embed"

// Spec is the hand-written OpenAPI 3 contract (openapi.yaml).
//
//go:embed openapi.yaml
var Spec []byte

// UIPage is the HTML page that renders Spec with Swagger UI.
//
//go:embed docs.html
var UIPage []byte
