//go:build !darwin || !cgo

package control

import (
	"errors"
	"fmt"
)

// Approved returns an error: only macOS built with cgo can check an authorization.
func Approved(Form) error {
	return fmt.Errorf("control: check the authorization: %w", errors.ErrUnsupported)
}
