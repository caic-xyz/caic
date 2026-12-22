// audit schema v2: OAuth and MCP authorization and tool operation events

// Package v2 defines version 2 of the persisted OAuth and MCP audit event schema.
package v2

import "github.com/maruel/apisdkgen/apidto"

// Event records one authorization or tool operation.
type Event struct {
	Time      apidto.Time `json:"time"`
	UserID    string      `json:"userID,omitempty"`
	Subject   string      `json:"subject,omitempty"`
	Scopes    []string    `json:"scopes,omitempty"`
	Operation string      `json:"operation"`
	Name      string      `json:"name"`
	Args      string      `json:"args,omitempty"`
	Decision  string      `json:"decision"`
	Status    string      `json:"status,omitempty"`
}
