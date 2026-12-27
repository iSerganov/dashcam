//go:build darwin && cgo

package control

/*
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <stdlib.h>
#include <CoreFoundation/CoreFoundation.h>
#include <Security/Authorization.h>
#include <Security/AuthorizationDB.h>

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

// dashcam_rule returns the rule of the right: an admin must authenticate for each authorization.
// dashcamd asks as root, so allow-root must be false, or it would find every authorization approved.
// The timeout is how old the password or touch may be when dashcamd checks the authorization. With 0
// macOS finds each one expired, and asks the app's user for nothing.
static CFDictionaryRef dashcam_rule(void) {
	int seconds = 10;
	CFNumberRef timeout = CFNumberCreate(NULL, kCFNumberIntType, &seconds);
	const void *keys[] = {CFSTR("class"), CFSTR("allow-root"), CFSTR("group"), CFSTR("session-owner"),
		CFSTR("authenticate-user"), CFSTR("shared"), CFSTR("timeout")};
	const void *values[] = {CFSTR("user"), kCFBooleanFalse, CFSTR("admin"), kCFBooleanFalse,
		kCFBooleanTrue, kCFBooleanFalse, timeout};
	CFDictionaryRef rule = CFDictionaryCreate(NULL, keys, values, sizeof(keys) / sizeof(keys[0]),
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFRelease(timeout);
	return rule;
}

static void dashcam_compare(const void *key, const void *want, void *have) {
	CFDictionaryRef *found = have;
	if (*found == NULL) {
		return;
	}
	CFTypeRef value = CFDictionaryGetValue(*found, key);
	if (value == NULL || !CFEqual(value, want)) {
		*found = NULL;
	}
}

// dashcam_right_defined reports whether the authorization database holds the right name with
// every value of dashcam_rule. Reading it needs no privilege.
static int dashcam_right_defined(const char *name) {
	CFDictionaryRef have = NULL;
	if (AuthorizationRightGet(name, &have) != errAuthorizationSuccess || have == NULL) {
		return 0;
	}
	CFDictionaryRef rule = dashcam_rule();
	CFDictionaryRef matching = have;
	CFDictionaryApplyFunction(rule, dashcam_compare, &matching);
	CFRelease(rule);
	CFRelease(have);
	return matching != NULL;
}

static OSStatus dashcam_define_right(const char *name) {
	AuthorizationRef ref;
	OSStatus status = AuthorizationCreate(NULL, kAuthorizationEmptyEnvironment, kAuthorizationFlagDefaults, &ref);
	if (status != errAuthorizationSuccess) {
		return status;
	}
	CFDictionaryRef rule = dashcam_rule();
	status = AuthorizationRightSet(ref, name, rule, CFSTR("Pause or resume Dashcam's recording."), NULL, NULL);
	CFRelease(rule);
	AuthorizationFree(ref, kAuthorizationFlagDefaults);
	return status;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"unsafe"
)

// errNotRoot is returned when Right must be written by a process that is not root, which macOS
// would ask the user about.
var errNotRoot = errors.New("only root can define it")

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

// DefineRight makes sure the authorization database holds Right with the rule Approved relies on,
// and reports whether it had to write it. Until it returns nil, a request must not be approved:
// macOS falls back to a weaker rule for a right it does not know.
func DefineRight() (written bool, err error) {
	if rightDefined(Right) {
		return false, nil
	}
	if os.Geteuid() != 0 {
		return false, fmt.Errorf("control: define %s: %w", Right, errNotRoot)
	}
	name := C.CString(Right)
	defer C.free(unsafe.Pointer(name))
	if status := C.dashcam_define_right(name); status != C.errAuthorizationSuccess {
		return false, fmt.Errorf("control: define %s: OSStatus %d", Right, int32(status))
	}
	if !rightDefined(Right) {
		return false, fmt.Errorf("control: define %s: the database does not hold the rule written to it", Right)
	}
	return true, nil
}

// rightDefined reports whether the database holds the right called name with Right's rule.
func rightDefined(name string) bool {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	return C.dashcam_right_defined(cname) != 0
}
