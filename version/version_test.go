package version

import "testing"

// TestVersion_Defaults pins the unset defaults of the build metadata: without -ldflags the
// startup log and the MCP server info must show "unset" instead of an empty string, so an
// operator can tell an unstamped build from a stamped one.
func TestVersion_Defaults(t *testing.T) {
	for name, got := range map[string]string{"Release": Release, "Commit": Commit, "BuildTime": BuildTime} {
		if got != "unset" {
			t.Errorf("%s = %q, want unset", name, got)
		}
	}
}
