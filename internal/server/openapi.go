package server

import _ "embed" // the OpenAPI document

// openAPIDocument is the OpenAPI 3.1 description of every route of the
// route table, written by hand; tests hold it to the route table and to
// the JSON of the types of internal/api.
//
//go:embed openapi.json
var openAPIDocument []byte

// openAPI answers the OpenAPI document; it needs no token.
func (s *Server) openAPI(*call) (any, error) {
	return rawAnswer{contentType: "application/json", body: openAPIDocument}, nil
}
