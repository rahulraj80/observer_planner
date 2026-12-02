package sdkapptoken

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
)

// Prefix tags an app token, so a leaked one is recognisable (secret
// scanners) and never mistaken for an SDK key (sbk_) or a key grant (sbsk1.).
const Prefix = "sbat1_"

// ScopeSandbox lets an app create, use and delete sandboxes through the node.
const ScopeSandbox = "sdk:sandbox"

// scopes is the closed scope vocabulary.
var scopes = []string{ScopeSandbox}

// Scopes returns the scope vocabulary (a copy).
func Scopes() []string { return append([]string(nil), scopes...) }

// Status is an app's state.
type Status string

// The app states.
const (
	StatusPending  Status = "pending"
	StatusApproved Status = "approved"
	StatusDenied   Status = "denied"
	StatusRevoked  Status = "revoked"
)

// Event moves an app between states.
type Event string

// The events.
const (
	EventApprove Event = "approve"
	EventDeny    Event = "deny"
	EventRevoke  Event = "revoke"
)

// transitions is the lifecycle table.
var transitions = map[Status]map[Event]Status{
	StatusPending:  {EventApprove: StatusApproved, EventDeny: StatusDenied},
	StatusApproved: {EventRevoke: StatusRevoked},
}

// ErrTransition refuses an event the table does not allow.
var ErrTransition = errors.New("sdkapptoken: that change is not allowed in this state")

// Transition returns the state after ev.
func Transition(s Status, ev Event) (Status, error) {
	if n, ok := transitions[s][ev]; ok {
		return n, nil
	}
	return s, fmt.Errorf("%w (%s an app that is %s)", ErrTransition, ev, s)
}

// App is one app's record. It never holds the token, only its hash.
type App struct {
	// ID is the node's name for the app ("app_" and 16 hex).
	ID string `json:"id"`
	// Name is what the app called itself (its service name).
	Name string `json:"name"`
	// Scopes are what the app asked for and, once approved, may use.
	Scopes []string `json:"scopes"`
	// TokenHash is the SHA-256 (hex) of the token.
	TokenHash string `json:"token_hash"`
	Status    Status `json:"status"`
	// RequestedAt, DecidedAt: when it asked and when a person decided.
	RequestedAt time.Time `json:"requested_at"`
	DecidedAt   time.Time `json:"decided_at,omitempty"`
	// DecidedBy says where the decision came from ("dashboard").
	DecidedBy string `json:"decided_by,omitempty"`
}

// HasScope reports whether the app holds scope.
func (a App) HasScope(scope string) bool {
	for _, s := range a.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// nameRE is an app name: what a service name usually is.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,63}$`)

// CheckName refuses an app name the dashboard could not show plainly.
func CheckName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("the app name %q is not 1 to 64 letters, digits, spaces or . _ - (starting with a letter or digit)", name)
	}
	return nil
}

// CheckScopes refuses an empty list or a scope outside the vocabulary.
func CheckScopes(asked []string) ([]string, error) {
	if len(asked) == 0 {
		return nil, fmt.Errorf("name at least one scope (%s)", strings.Join(scopes, ", "))
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range asked {
		if !contains(scopes, s) {
			return nil, fmt.Errorf("%q is not a scope an app token can hold (%s)", s, strings.Join(scopes, ", "))
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out, nil
}

// Mint makes a token and its app record (pending) from 32 random bytes and
// an 8-byte id read from random. The token is returned once; the record
// holds its hash.
func Mint(random io.Reader, name string, asked []string, now time.Time) (token string, app App, err error) {
	if err := CheckName(name); err != nil {
		return "", App{}, err
	}
	sc, err := CheckScopes(asked)
	if err != nil {
		return "", App{}, err
	}
	buf := make([]byte, 40)
	if _, err := io.ReadFull(random, buf); err != nil {
		return "", App{}, fmt.Errorf("sdkapptoken.Mint: %w", err)
	}
	token = Prefix + base64.RawURLEncoding.EncodeToString(buf[:32])
	app = App{
		ID: "app_" + hex.EncodeToString(buf[32:]), Name: name, Scopes: sc,
		TokenHash: Hash(token), Status: StatusPending, RequestedAt: now.UTC(),
	}
	return token, app, nil
}

// Hash is the stored form of a token.
func Hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Bearer reads an app token from an Authorization header value ("" when it
// holds none).
func Bearer(header string) string {
	h := strings.TrimSpace(header)
	if len(h) < 7 || !strings.EqualFold(h[:7], "bearer ") {
		return ""
	}
	t := strings.TrimSpace(h[7:])
	if !strings.HasPrefix(t, Prefix) {
		return ""
	}
	return t
}

// Refusal is why Check refused: an HTTP status, a closed code and one plain
// sentence.
type Refusal struct {
	Status  int    `json:"-"`
	Code    string `json:"error"`
	Message string `json:"message"`
}

// The refusal codes.
const (
	CodeUnauthorized      = "unauthorized"
	CodeAppPending        = "app_pending"
	CodeAppDenied         = "app_denied"
	CodeAppRevoked        = "app_revoked"
	CodeInsufficientScope = "insufficient_scope"
)

// Check finds the app the token belongs to and decides whether it may use
// scope. A nil refusal admits.
func Check(apps []App, token, scope string) (App, *Refusal) {
	if token == "" {
		return App{}, &Refusal{Status: 401, Code: CodeUnauthorized, Message: "This call needs an app token. Ask the node for one (POST /api/sdk/apps/token) and have a person approve it on the Observer dashboard."}
	}
	h := Hash(token)
	for _, a := range apps {
		if subtle.ConstantTimeCompare([]byte(a.TokenHash), []byte(h)) != 1 {
			continue
		}
		switch a.Status {
		case StatusPending:
			return a, &Refusal{Status: 403, Code: CodeAppPending, Message: fmt.Sprintf("The app %q is waiting for a person to approve it on the Observer dashboard (Terminals > Sandboxes > Apps).", a.Name)}
		case StatusDenied:
			return a, &Refusal{Status: 403, Code: CodeAppDenied, Message: fmt.Sprintf("A person declined the app %q on the Observer dashboard. Ask for a new token if that was a mistake.", a.Name)}
		case StatusRevoked:
			return a, &Refusal{Status: 403, Code: CodeAppRevoked, Message: fmt.Sprintf("The app %q was revoked on the Observer dashboard. Ask for a new token.", a.Name)}
		}
		if !a.HasScope(scope) {
			return a, &Refusal{Status: 403, Code: CodeInsufficientScope, Message: fmt.Sprintf("The app %q was not given the %s scope.", a.Name, scope)}
		}
		return a, nil
	}
	return App{}, &Refusal{Status: 401, Code: CodeUnauthorized, Message: "This node does not know that app token. Ask the node for a new one."}
}

// PendingCap bounds the apps waiting for a decision, so a local process
// cannot flood the dashboard.
const PendingCap = 20

// CanRequest refuses a new request while PendingCap apps already wait.
func CanRequest(apps []App) error {
	n := 0
	for _, a := range apps {
		if a.Status == StatusPending {
			n++
		}
	}
	if n >= PendingCap {
		return fmt.Errorf("%d apps are already waiting for a person to approve them on the Observer dashboard; decide those first", n)
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
