package cloudauth

import (
	"testing"

	"driftguard/internal/sandbox"
)

// TestMain refuses to run this package's tests outside the hermetic sandbox
// (scripts/sandbox-test.sh), so no test can ever see real cloud credentials,
// cloud CLIs, or LLM/API keys from the developer's machine.
func TestMain(m *testing.M) { sandbox.Main(m) }
