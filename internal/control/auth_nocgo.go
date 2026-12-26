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

// DefineRight returns an error: only macOS built with cgo has an authorization database to write.
func DefineRight() (written bool, err error) {
	return false, fmt.Errorf("control: define %s: %w", Right, errors.ErrUnsupported)
}
