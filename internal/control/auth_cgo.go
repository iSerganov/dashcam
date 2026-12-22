//go:build darwin && cgo

package control

/*
#cgo LDFLAGS: -framework Security
#include <stdlib.h>
#include <Security/Authorization.h>

// dashcam_approved turns form back into an authorization and asks whether it holds the right
// name, without showing any dialog.
static OSStatus dashcam_approved(const AuthorizationExternalForm *form, const char *name) {
	AuthorizationRef ref;
	OSStatus status = AuthorizationCreateFromExternalForm(form, &ref);
	if (status != errAuthorizationSuccess) {
		return status;
	}
	AuthorizationItem item = {name, 0, NULL, 0};
	AuthorizationRights rights = {1, &item};
	status = AuthorizationCopyRights(ref, &rights, NULL, kAuthorizationFlagExtendRights, NULL);
	AuthorizationFree(ref, kAuthorizationFlagDefaults);
	return status;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// Form must be exactly as long as the SDK's AuthorizationExternalForm: this fails to compile if
// it is not.
var _ = [1]struct{}{}[len(Form{})-C.kAuthorizationExternalFormLength]

// Approved returns nil when form is an authorization that holds Right: the user approved it in
// macOS's dialog. It shows no dialog itself.
func Approved(form Form) error {
	var ext C.AuthorizationExternalForm
	for i, b := range form {
		ext.bytes[i] = C.char(b)
	}
	name := C.CString(Right)
	defer C.free(unsafe.Pointer(name))
	if status := C.dashcam_approved(&ext, name); status != C.errAuthorizationSuccess {
		return fmt.Errorf("control: the authorization does not hold %s: OSStatus %d", Right, int32(status))
	}
	return nil
}
