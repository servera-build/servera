// Package docs embeds the Markdown documentation so the CLI (`servera docs`) and the MCP
// server (search-docs / fetch-docs) can serve it offline, matching the installed version.
package docs

import "embed"

// FS holds the user-facing documentation: guides, architecture, ADRs and the roadmap. The
// research notes stay in the repository only.
//
//go:embed *.md adr/*.md architecture/*.md guides/*.md
var FS embed.FS

// OpenAPI is the API reference shipped with this version of the control plane.
//
//go:embed api/openapi.json
var OpenAPI []byte
