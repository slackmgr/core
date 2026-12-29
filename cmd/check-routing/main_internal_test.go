package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const rulesSettings = `
strictAlertTypes: [compliance]
routingRules:
  - {name: DP, owner: DP, equals: [dp], hasPrefix: [dp-, dp/], channel: C1000000001}
  - {name: DP-C, owner: DP, alertType: compliance, equals: [dp], hasPrefix: [dp-, dp/], channel: C1000000002}
  - {name: WEB, owner: WEB, equals: [web], channel: C2000000001}
  - {name: TIPS, owner: TIPS, matchesRegex: [-tips-], channel: C3000000001}
  - {name: FB, matchAll: true, channel: C0000000001}
  - {name: FB-C, alertType: compliance, matchAll: true, channel: C0000000002}
`

const routesSettings = `
keySeparators: ["-", "/"]
strictAlertTypes: [compliance]
fallback: {channels: {default: C0000000001, compliance: C0000000002}}
routes:
  - {name: DP, owner: DP, keys: [dp], channels: {default: C1000000001, compliance: C1000000002}}
  - {name: WEB, owner: WEB, keys: [web], channels: {default: C2000000001}}
  - {name: TIPS, owner: TIPS, keys: ["*-tips-*"], channels: {default: C3000000001}}
`

func writeFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// runCheck returns the exit code, stdout and stderr.
func runCheck(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer

	code := run(args, &stdout, &stderr)

	return code, stdout.String(), stderr.String()
}

func TestRunValid(t *testing.T) {
	t.Parallel()

	path := writeFile(t, routesSettings)

	code, stdout, stderr := runCheck("-strict", path)
	assert.Equal(t, exitValid, code)
	assert.Equal(t, "VALID: "+path+" (3 routes, 0 routing rules, 0 warnings)\n", stdout)
	assert.Empty(t, stderr)

	code, stdout, _ = runCheck("-old", path, path)
	assert.Equal(t, exitValid, code)
	assert.Contains(t, stdout, "\n0 routing differences")
}

func TestRunInvalid(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := runCheck("-old", writeFile(t, routesSettings), writeFile(t, "routes: [{names: a}]"))
	assert.Equal(t, exitInvalid, code)
	assert.Contains(t, stdout, "INVALID: ")
	assert.Contains(t, stdout, "field names not found")
	assert.NotContains(t, stdout, "differences")
	assert.Empty(t, stderr)
}

func TestRunWarnings(t *testing.T) {
	t.Parallel()

	path := writeFile(t, "fallback: {channels: {default: C0000000001}}")

	code, stdout, _ := runCheck(path)
	assert.Equal(t, exitValid, code)
	assert.Contains(t, stdout, "WARNING: there are no routes")
	assert.Contains(t, stdout, "\nVALID: ")

	// The differences are shown also when the warnings make the check fail.
	code, stdout, _ = runCheck("-strict", "-old", writeFile(t, routesSettings), path)
	assert.Equal(t, exitInvalid, code)
	assert.Contains(t, stdout, "\nINVALID: ")
	assert.NotContains(t, stdout, "\nVALID: ")
	assert.Contains(t, stdout, "channel: DP (owner DP) C1000000001 -> FALLBACK (owner none) C0000000001")
}

func TestRunInvalidOldFile(t *testing.T) {
	t.Parallel()

	code, stdout, _ := runCheck("-old", writeFile(t, "routes: [a]"), writeFile(t, routesSettings))
	assert.Equal(t, exitValid, code, "the new file can be the fix")
	assert.Contains(t, stdout, "Cannot compare the routing")
}

func TestRunDifferences(t *testing.T) {
	t.Parallel()

	args := []string{
		"-keys", writeFile(t, "\n WEB-Real-Key \nunknown\n"),
		"-old", writeFile(t, rulesSettings), writeFile(t, routesSettings),
	}

	code, stdout, _ := runCheck(args...)
	assert.Equal(t, exitValid, code, "differences are not errors")
	assert.Contains(t, stdout, `channel: FB (owner none) C0000000001 -> WEB (owner WEB) C2000000001
  alert types: none,other-alert-type
  route keys:  "web-" "web-real-key" "web-zzz" "web/" "web/zzz"
`)
	assert.Contains(t, stdout, "channel: TIPS (owner TIPS) C3000000001 -> WEB (owner WEB) C2000000001\n")
	assert.Contains(t, stdout, "\n2 routing differences")
	assert.NotContains(t, stdout, `"dp`)
	assert.NotContains(t, stdout, `"unknown"`)
	assert.NotContains(t, stdout, "compliance", "strict in both files")

	_, stdout, _ = runCheck(append([]string{"-max", "1"}, args...)...)
	assert.Contains(t, stdout, `route keys:  "web-" and 4 more`)
}

func TestRunDifferencesInWildcards(t *testing.T) {
	t.Parallel()

	const fallback = "fallback: {channels: {default: C0000000001}}\n"

	tests := []struct {
		name, before, after, want string
	}{
		{
			name:   "order of overlapping wildcards",
			before: `routes: [{name: A, keys: ["*-a-*"], channels: {default: C1000000001}}, {name: B, keys: ["*-b"], channels: {default: C2000000001}}]`,
			after:  `routes: [{name: B, keys: ["*-b"], channels: {default: C2000000001}}, {name: A, keys: ["*-a-*"], channels: {default: C1000000001}}]`,
			want:   "channel: A (owner none) C1000000001 -> B (owner none) C2000000001",
		},
		{
			name:   "prefix no longer covers a suffix",
			before: `routes: [{name: A, keys: ["a*"], channels: {default: C1000000001}}, {name: B, keys: ["*-b"], channels: {default: C2000000001}}]`,
			after:  `routes: [{name: A, keys: ["a"], channels: {default: C1000000001}}, {name: B, keys: ["*-b"], channels: {default: C2000000001}}]`,
			want:   "channel: A (owner none) C1000000001 -> B (owner none) C2000000001",
		},
		{
			name:   "unusual separator",
			before: `{routes: [{name: A, keys: [a], channels: {default: C1000000001}}], keySeparators: [":"]}`,
			after:  `{routes: [{name: A, keys: [a], channels: {default: C1000000001}}], keySeparators: ["-"]}`,
			want:   `"a:" "a:zzz"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			before, after := tt.before, tt.after
			if before[0] == '{' {
				before = before[:len(before)-1] + ", fallback: {channels: {default: C0000000001}}}"
				after = after[:len(after)-1] + ", fallback: {channels: {default: C0000000001}}}"
			} else {
				before, after = fallback+before, fallback+after
			}

			_, stdout, _ := runCheck("-old", writeFile(t, before), writeFile(t, after))
			assert.Contains(t, stdout, tt.want)
		})
	}
}

func TestRunOwnerDifference(t *testing.T) {
	t.Parallel()

	_, stdout, _ := runCheck(
		"-old", writeFile(t, `routingRules: [{name: FB, owner: WEB, matchAll: true, channel: C0000000001}]`),
		writeFile(t, `routingRules: [{name: B, equals: [b], channel: C0000000001}]`))
	assert.Contains(t, stdout, "owner: FB (owner WEB) C0000000001 -> B (owner none) C0000000001")
	assert.Contains(t, stdout, "channel: FB (owner WEB) C0000000001 -> no match")
}

func TestRunUsageErrors(t *testing.T) {
	t.Parallel()

	valid := writeFile(t, routesSettings)

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing argument", want: "usage:"},
		{name: "too many arguments", args: []string{valid, valid}, want: "usage:"},
		{name: "unknown flag", args: []string{"-foo"}, want: "flag provided but not defined"},
		{name: "missing file", args: []string{"missing.yaml"}, want: "missing.yaml"},
		{name: "missing old file", args: []string{"-old", "missing.yaml", valid}, want: "missing.yaml"},
		{name: "missing keys file", args: []string{"-keys", "missing.txt", valid}, want: "reading route keys"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			code, stdout, stderr := runCheck(tt.args...)
			assert.Equal(t, exitError, code)
			assert.Contains(t, stderr, tt.want)
			assert.Empty(t, stdout)
		})
	}

	code, _, stderr := runCheck("-h")
	assert.Equal(t, exitValid, code)
	assert.Contains(t, stderr, "usage:")
}

func TestRunReportsRegexItCannotCompare(t *testing.T) {
	t.Parallel()

	path := writeFile(t, `routingRules: [{name: A, matchesRegex: ["^a.*b$", 'c\.d'], channel: C0000000001}]`)

	_, stdout, _ := runCheck("-old", path, path)
	assert.Contains(t, stdout, "Cannot make route keys for the regular expression ^a.*b$")
	assert.NotContains(t, stdout, `c\.d`)
	assert.Contains(t, stdout, "\nINCOMPLETE: 1 regular expressions")
}
