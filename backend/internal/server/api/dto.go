// API shared types: Validatable, EmptyReq, gen-contracts go:generate

// Package api provides shared API infrastructure (error codes, validation interface)
// used across all API versions. Version-specific types live in sub-packages
// (e.g. api/v1).
package api

//go:generate go run github.com/caic-xyz/caic/backend/internal/cmd/gen-contracts

// Validatable is implemented by request types that can validate their fields.
type Validatable interface {
	Validate() error
}

// EmptyReq is used for endpoints that take no request body.
type EmptyReq struct{}

// Validate is a no-op for empty requests.
func (EmptyReq) Validate() error { return nil }
