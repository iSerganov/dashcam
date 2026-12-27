import Foundation
import Security

/// The right dashcamd defines and checks, control.Right in Go.
private let right = "com.github.iserganov.dashcam.pause"

/// Has macOS ask the user for Touch ID or the password, and calls use with the approval in the form
/// that dashcamd can check. Returns nil, without calling use, when the user cancels. The approval
/// is destroyed afterwards, so it approves one request only.
func withApproval<T>(_ use: (Data) -> Result<T, AskError>) -> Result<T, AskError>? {
    var authorization: AuthorizationRef?
    var status = AuthorizationCreate(nil, nil, [], &authorization)
    guard status == errAuthorizationSuccess, let authorization else { return .failure(refusal(status)) }
    defer { AuthorizationFree(authorization, [.destroyRights]) }

    status = right.withCString { name in
        var item = AuthorizationItem(name: name, valueLength: 0, value: nil, flags: 0)
        return withUnsafeMutablePointer(to: &item) { items in
            var rights = AuthorizationRights(count: 1, items: items)
            // Without preAuthorize, only this process could use the approval.
            return AuthorizationCopyRights(authorization, &rights, nil, [.interactionAllowed, .extendRights, .preAuthorize], nil)
        }
    }
    if status == errAuthorizationCanceled { return nil }
    guard status == errAuthorizationSuccess else { return .failure(refusal(status)) }

    var form = AuthorizationExternalForm()
    status = AuthorizationMakeExternalForm(authorization, &form)
    guard status == errAuthorizationSuccess else { return .failure(refusal(status)) }
    return use(withUnsafeBytes(of: &form) { Data($0) })
}

private func refusal(_ status: OSStatus) -> AskError {
    .failed("macOS did not approve it: " + (SecCopyErrorMessageString(status, nil) as String? ?? "error \(status)"))
}
