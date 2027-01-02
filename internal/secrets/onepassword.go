//go:build secrets_1password

package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"

	"github.com/1password/onepassword-sdk-go"
)

// accountEnvVar is the variable the op CLI reads its account from. A ref
// with no account part falls back to it.
const accountEnvVar = "OP_ACCOUNT"

func init() {
	Register("1password", onePassword{getenv: os.Getenv, connect: connectDesktopApp})
}

// environmentReader is the two SDK calls the provider makes: one for
// Fetch, and one for ResolveSecret.
type environmentReader interface {
	GetVariables(ctx context.Context, environmentID string) (onepassword.GetVariablesResponse, error)
	Resolve(ctx context.Context, secretReference string) (string, error)
}

// onePassword reads a 1Password Environment through the 1Password desktop
// app. Its fields are the two things a test replaces: the host environment
// and the SDK client.
type onePassword struct {
	getenv  func(string) string
	connect func(ctx context.Context, account string) (environmentReader, error)
}

// Fetch returns the variables of the Environment that ref names. The
// Masked flag is ignored: every variable is injected whether or not the
// app hides its value. An empty value is passed through as empty.
func (p onePassword) Fetch(ctx context.Context, ref string) ([]Var, error) {
	account, envID, err := p.parseRef(ref)
	if err != nil {
		return nil, err
	}
	client, err := p.connect(ctx, account)
	if err != nil {
		return nil, explainError(err)
	}
	resp, err := client.GetVariables(ctx, envID)
	if err != nil {
		return nil, explainError(err)
	}
	vars := make([]Var, len(resp.Variables))
	for i, v := range resp.Variables {
		vars[i] = Var{Name: v.Name, Value: v.Value}
	}
	return vars, nil
}

// ResolveSecret returns the secret that an "op://vault/item/field" reference
// names, such as the private key field of an SSH Key item. It uses the
// desktop app in the way Fetch does, so the macOS library check still runs
// before the client opens, and the account is OP_ACCOUNT, as for a Fetch ref
// with no account part.
//
// The SDK returns a string, so the value cannot be cleared from memory. It
// is never put in an error.
func (p onePassword) ResolveSecret(ctx context.Context, ref string) (string, error) {
	if !strings.HasPrefix(ref, "op://") {
		return "", fmt.Errorf("1password reference %q is not an op:// reference", ref)
	}
	account := p.getenv(accountEnvVar)
	if account == "" {
		return "", fmt.Errorf("no 1password account for %s: set %s to your account name", ref, accountEnvVar)
	}
	client, err := p.connect(ctx, account)
	if err != nil {
		return "", explainError(err)
	}
	value, err := client.Resolve(ctx, ref)
	if err != nil {
		return "", explainError(err)
	}
	return value, nil
}

// parseRef splits "[<account>/]<env-id>" on the last slash: an Environment
// ID has no slash, but an account name might. With no account part it uses
// OP_ACCOUNT.
func (p onePassword) parseRef(ref string) (account, envID string, err error) {
	envID = ref
	hasAccount := false
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		account, envID, hasAccount = ref[:i], ref[i+1:], true
	}
	if envID == "" {
		return "", "", fmt.Errorf("1password ref %q has no Environment ID: use 1password:<account>/<env-id>", ref)
	}
	if hasAccount && account == "" {
		return "", "", fmt.Errorf("1password ref %q has an empty account: use 1password:<account>/<env-id>", ref)
	}
	if !hasAccount {
		account = p.getenv(accountEnvVar)
	}
	if account == "" {
		return "", "", fmt.Errorf(
			"1password ref %q has no account: use 1password:<account>/<env-id>, or set %s and use 1password:<env-id>",
			ref, accountEnvVar)
	}
	return account, envID, nil
}

// desktopClient keeps the SDK client reachable for as long as it is in
// use. The SDK releases a client from a finalizer, and Environments()
// returns a value that does not reference the *Client, so without the
// KeepAlive the client could be released in the middle of a call.
type desktopClient struct {
	client *onepassword.Client
}

func (d desktopClient) GetVariables(ctx context.Context, environmentID string) (onepassword.GetVariablesResponse, error) {
	resp, err := d.client.Environments().GetVariables(ctx, environmentID)
	runtime.KeepAlive(d.client)
	return resp, err
}

func (d desktopClient) Resolve(ctx context.Context, secretReference string) (string, error) {
	value, err := d.client.Secrets().Resolve(ctx, secretReference)
	runtime.KeepAlive(d.client)
	return value, err
}

// connectDesktopApp authenticates through the 1Password desktop app. The
// app asks the user to approve access (Touch ID, password) when needed.
// On macOS, the app's SDK library is verified before the SDK loads it (see
// checkSDKLibrary).
func connectDesktopApp(ctx context.Context, account string) (environmentReader, error) {
	return connectChecked(ctx, account, checkSDKLibrary, newDesktopClient)
}

// connectChecked runs check and calls open only if check passes, so a
// library that fails the check is never handed to the SDK's loader. check
// returns the path the SDK will load, or "" where nothing is checked.
func connectChecked(
	ctx context.Context,
	account string,
	check func(context.Context) (string, error),
	open func(context.Context, string) (environmentReader, error),
) (environmentReader, error) {
	libPath, err := check(ctx)
	if err != nil {
		return nil, err
	}
	reader, err := open(ctx, account)
	if err != nil {
		if libPath != "" {
			err = explainLibraryLoad(libPath, err)
		}
		return nil, err
	}
	return reader, nil
}

// newDesktopClient creates the SDK client. This is where the SDK finds and
// loads the 1Password app's library.
func newDesktopClient(ctx context.Context, account string) (environmentReader, error) {
	client, err := onepassword.NewClient(ctx,
		onepassword.WithDesktopAppIntegration(account),
		onepassword.WithIntegrationInfo("ccodolo", Version()),
	)
	if err != nil {
		return nil, err
	}
	return desktopClient{client}, nil
}

// integrateHint is the app setting every desktop-integration failure comes
// back to. The label is the one 1Password's SDK docs give; the SDK's own
// error text still says "Integrate with other apps", an older label.
const integrateHint = "in the 1Password app, turn on Settings → Developer → Integrate with 1Password SDKs"

// explainedError is an error that already says what to do about it, so
// explainError passes it through unchanged. Its text is msg alone; err is
// kept only for errors.Is and errors.As.
type explainedError struct {
	msg string
	err error
}

func (e *explainedError) Error() string { return e.msg }
func (e *explainedError) Unwrap() error { return e.err }

// errorHints maps text from SDK errors to what to do about it. The SDK is
// 0.x and its error text is not a stable contract, so explainError always
// keeps the original error, and an error that matches nothing here passes
// through unchanged.
var errorHints = []struct{ match, hint string }{
	{"desktop application not found", "the 1Password desktop app was not found; install it, then " + integrateHint},
	{"requires CGO", "this ccodolo binary was built without cgo, which the 1Password desktop integration needs on macOS and Linux; install the ccodolo-1password release build"},
	// On macOS, explainLibraryLoad replaces this with a checklist.
	{"failed to open library", "the 1Password app's SDK library could not be loaded; update the 1Password app, then " + integrateHint},
	{"failed to load send_message", "the 1Password app's SDK library is not the version this build expects; update the 1Password app"},
	{"failed to load free_message", "the 1Password app's SDK library is not the version this build expects; update the 1Password app"},
	{"connection channel is closed", integrateHint},
	{"unexpectedly dropped by the desktop app", "make sure the 1Password app is running and unlocked; " + integrateHint},
}

// explainError puts a short fix in front of an SDK error it recognises.
func explainError(err error) error {
	var done *explainedError
	if errors.As(err, &done) {
		return err
	}
	var expired *onepassword.DesktopSessionExpiredError
	if errors.As(err, &expired) {
		return fmt.Errorf("the 1Password session expired or the request was not approved; unlock the 1Password app and try again: %w", err)
	}
	var limited *onepassword.RateLimitExceededError
	if errors.As(err, &limited) {
		return fmt.Errorf("1Password is rate limiting requests; wait a little and try again: %w", err)
	}
	msg := err.Error()
	for _, h := range errorHints {
		if strings.Contains(msg, h.match) {
			return fmt.Errorf("%s: %w", h.hint, err)
		}
	}
	return err
}
