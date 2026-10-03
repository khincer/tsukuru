package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

// Method expressions on the interface: dropping either truth query turns these
// two lines into a compile error, which is the point of this file.
var (
	_ func(Provider, context.Context) ([]string, error)                             = Provider.UnresolvedPermissions
	_ func(Provider, context.Context) (map[string]string, error)                    = Provider.SessionStatusMap
	_ func(Provider, context.Context, []string) (map[string]json.RawMessage, error) = Provider.SessionErrors
)

// TestProviderFullSurface pins the contract's method set: the operational calls
// plus the truth queries startup recovery needs.
func TestProviderFullSurface(t *testing.T) {
	tp := reflect.TypeFor[Provider]()
	for _, m := range []string{"Connect", "ReplyPermission", "SendPrompt", "Abort", "Sessions",
		"UnresolvedPermissions", "SessionStatusMap", "SessionErrors"} {
		if _, ok := tp.MethodByName(m); !ok {
			t.Errorf("Provider has no method %s", m)
		}
	}
}

// ErrAlreadyResolved must stay a sentinel: wrapped by a provider, errors.Is still finds it.
func TestErrAlreadyResolvedSentinel(t *testing.T) {
	wrapped := fmt.Errorf("opencode: POST /permission/per_1/reply: status 404: %w", ErrAlreadyResolved)
	if !errors.Is(wrapped, ErrAlreadyResolved) {
		t.Errorf("errors.Is(%v, ErrAlreadyResolved) = false", wrapped)
	}
}
