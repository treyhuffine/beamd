package auth

import (
	"reflect"
	"testing"

	"github.com/dynamismlabs/beamd/internal/beamdapi"
)

// TestConformance_VerifyToken guards the verify-token response the edge parses,
// and the scope entries inside it, against the shared OpenAPI spec
// (internal/beamdapi). See the device-code conformance test for the regen
// workflow.
func TestConformance_VerifyToken(t *testing.T) {
	for _, tt := range []struct {
		name       string
		ours, spec any
	}{
		{"response", verifyTokenResponse{}, beamdapi.VerifyTokenResponse{}},
		{"scope entry", verifyTokenScope{}, beamdapi.VerifyTokenScope{}},
		{"refused scope", verifyTokenRefusal{}, beamdapi.RefusedScope{}},
	} {
		ours, spec := beamdapi.JSONFields(tt.ours), beamdapi.JSONFields(tt.spec)
		if !reflect.DeepEqual(ours, spec) {
			t.Errorf("verify-token %s JSON field drift:\n  ours=%v\n  spec=%v", tt.name, ours, spec)
		}
	}
	// The scope entries of the response are the type compared above.
	entry := reflect.TypeFor[beamdapi.VerifyTokenResponse]()
	scopes, _ := entry.FieldByName("Scopes")
	if got := scopes.Type.Elem().Elem(); got != reflect.TypeFor[beamdapi.VerifyTokenScope]() {
		t.Errorf("spec's scope entries are %v, not VerifyTokenScope", got)
	}
}
