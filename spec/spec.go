// Package spec holds the JSON Schemas that define the shape of every
// Chroniclr record. Loading and writing records validate against them at run
// time, so the published schemas and the tool cannot disagree.
package spec

import "embed"

// Schemas holds decision.schema.json and the schemas of the other record kinds.
//
//go:embed *.schema.json
var Schemas embed.FS

// BaseURL is the prefix of every schema's $id.
const BaseURL = "https://github.com/kawasima/chroniclr/spec/"
