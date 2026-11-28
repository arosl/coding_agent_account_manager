package installscript

// Tests for the arosl fork's changes to install.sh (FORK.md): the
// --archive-sha256 pins, and the cosign signature of a -herdr.<n> release.

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	pinA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	pinB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestArchivePinFor(t *testing.T) {
	cases := []struct {
		name string
		args string
		ok   bool
		want string
	}{
		{"no pins", ``, true, ""},
		{"this platform's pin", `--archive-sha256=linux_amd64=` + pinA + ` --archive-sha256=linux_arm64=` + pinB, true, pinA},
		{"two-argument form", `--archive-sha256 linux_arm64=` + pinB + ` --archive-sha256 linux_amd64=` + pinA, true, pinA},
		{"plain pin", `--archive-sha256=` + pinB, true, pinB},
		{"platform pin wins over a plain one", `--archive-sha256=` + pinB + ` --archive-sha256=linux_amd64=` + pinA, true, pinA},
		{"no pin for this platform", `--archive-sha256=linux_arm64=` + pinB, false, ""},
		{"short hex", `--archive-sha256=linux_amd64=abc`, false, ""},
		{"upper-case hex", `--archive-sha256=linux_amd64=` + strings.ToUpper(pinA), false, ""},
		// ACFS spells nhm's platforms with a dash and passes caam's alike.
		{"ACFS's platform spelling", `--archive-sha256 linux-amd64=` + pinA + ` --archive-sha256 linux-arm64=` + pinB, true, pinA},
		{"ACFS's spelling, other platform only", `--archive-sha256 linux-arm64=` + pinB, false, ""},
		{"no separator in the platform", `--archive-sha256=linuxamd64=` + pinA, false, ""},
		{"flag without a value", `--archive-sha256`, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stdout, stderr, code := runInstallFunc(t, nil, ``, `parse_args `+tc.args+`; archive_pin_for linux_amd64`, "")
			if tc.ok != (code == 0) {
				t.Fatalf("exit %d, want success=%v; stdout=%s stderr=%s", code, tc.ok, stdout, stderr)
			}
			if got := strings.TrimSpace(stdout); got != tc.want {
				t.Errorf("pin = %q, want %q", got, tc.want)
			}
		})
	}
}

// installStubs make try_binary_install download "archive" bytes for a
// linux_amd64 release without the network; verify_release_assets and the
// source build only leave a marker.
const installStubs = `ensure_json_tool() { return 0; }
get_release() { echo '{}'; }
select_release_asset() { printf 'v9.9.9\nhttps://example.test/caam_9.9.9_linux_amd64.tar.gz\ncaam_9.9.9_linux_amd64.tar.gz\n'; }
get_installed_version() { :; }
download_file() { printf 'tampered-archive' > "$2"; }
verify_release_assets() { echo "VERIFY-RAN" >&2; return 0; }
try_go_install() { echo "SOURCE-BUILD" >&2; return 0; }`

// A pinned archive that does not match is refused before anything in the
// release is trusted, and the installer exits instead of building from source.
func TestPinnedArchiveMismatchExits(t *testing.T) {
	setup := installStubs + `
ARCHIVE_PIN=` + sha256Hex("verified-archive")
	stdout, stderr, code := runInstallFunc(t, nil, setup, `try_binary_install linux_amd64; echo "RETURNED $?"`, "")
	if code != 3 {
		t.Fatalf("exit %d, want 3 (verification failed); stdout=%s stderr=%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "not its --archive-sha256 pin") {
		t.Errorf("no pin mismatch message; stderr=%s", stderr)
	}
	for _, marker := range []string{"VERIFY-RAN", "SOURCE-BUILD", "RETURNED"} {
		if strings.Contains(stdout+stderr, marker) {
			t.Errorf("%s after a pin mismatch; stdout=%s stderr=%s", marker, stdout, stderr)
		}
	}
}

// A pinned install whose binary path fails never falls back to a source
// build, which cannot match the pin; unmatched pins refuse before any download.
func TestPinnedInstallHasNoSourceFallback(t *testing.T) {
	setup := `detect_platform() { echo linux_amd64; }
try_binary_install() { echo "BINARY-TRIED" >&2; return 1; }
try_go_install() { echo "SOURCE-BUILD" >&2; return 0; }
get_installed_version() { :; }`

	stdout, stderr, code := runInstallFunc(t, nil, setup, `main --archive-sha256 linux_amd64=`+pinA, "")
	if code != 4 || !strings.Contains(stderr, "BINARY-TRIED") || strings.Contains(stderr, "SOURCE-BUILD") {
		t.Fatalf("exit %d, want 4 after the binary attempt and no source build; stdout=%s stderr=%s", code, stdout, stderr)
	}

	stdout, stderr, code = runInstallFunc(t, nil, setup, `main --archive-sha256 linux_arm64=`+pinB, "")
	if code != 3 || strings.Contains(stderr, "BINARY-TRIED") || strings.Contains(stderr, "SOURCE-BUILD") {
		t.Fatalf("exit %d, want 3 before any download; stdout=%s stderr=%s", code, stdout, stderr)
	}

	// Without pins, upstream's source fallback is unchanged.
	stdout, stderr, code = runInstallFunc(t, nil, setup, `main`, "")
	if code != 0 || !strings.Contains(stderr, "SOURCE-BUILD") {
		t.Fatalf("exit %d, want upstream's source build without pins; stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// pathWithout returns a PATH holding only the named tools, so cosign and
// minisign are absent whatever this machine has.
func pathWithout(t *testing.T, tools ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, tool := range tools {
		path, err := exec.LookPath(tool)
		if err != nil {
			continue
		}
		if err := os.Symlink(path, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A fork release (v<upstream version>-herdr.<n>) is signed with cosign by
// the fork's release.yml: upstream's minisign key cannot sign it. Every other
// version keeps upstream's policy.
func TestHerdrReleaseSignatureKind(t *testing.T) {
	for _, tc := range []struct {
		version string
		kind    string
	}{
		{"v0.1.27-herdr.1", "cosign"},
		{"0.1.27-herdr.0", "cosign"},
		{"v1.0.0-herdr.12+build.3", "cosign"},
		{"v0.1.27", "minisign"},
		{"v0.1.27-herdr", "minisign"},
		{"v0.1.27-herdr.01", "minisign"},
		{"v0.1.27-herdr.1.2", "minisign"},
		{"v0.1.27-rc.1", "minisign"},
		{"v0.1.27-xherdr.1", "minisign"},
		{"v0.1.17", "cosign"},
	} {
		t.Run(tc.version, func(t *testing.T) {
			stdout, stderr, code := runInstallFunc(t, []string{"RELEASE_VERSION=" + tc.version}, "",
				`release_signature_kind "$RELEASE_VERSION"`, "")
			if code != 0 || stdout != tc.kind+"\n" {
				t.Fatalf("signature kind: exit=%d stdout=%q stderr=%q; want %s", code, stdout, stderr, tc.kind)
			}
		})
	}
}

// herdrRelease is a fork release with its cosign signature only, as the
// fork's release.yml publishes it; download_file serves its SHA256SUMS.
const herdrRelease = `RELEASE='{"assets":[{"name":"SHA256SUMS","browser_download_url":"https://example.test/SHA256SUMS"},{"name":"SHA256SUMS.sig","browser_download_url":"https://example.test/SHA256SUMS.sig"}]}'
ARCHIVE="$TMPDIR/caam_9.9.9-herdr.1_linux_amd64.tar.gz"
printf 'verified-archive' > "$ARCHIVE"
download_file() {
    case "$1" in
        */SHA256SUMS) printf '%s  caam_9.9.9-herdr.1_linux_amd64.tar.gz\n' "$ARCHIVE_SUM" > "$2" ;;
        */SHA256SUMS.sig) printf 'fork cosign bundle\n' > "$2" ;;
        *) return 1 ;;
    esac
}`

const verifyHerdrRelease = `verify_release_assets "$RELEASE" v9.9.9-herdr.1 caam_9.9.9-herdr.1_linux_amd64.tar.gz "$ARCHIVE" "$TMPDIR"`

// cosign checks a fork release against the fork's own release.yml identity.
func TestHerdrReleaseVerifiedWithForkCosignIdentity(t *testing.T) {
	setup := herdrRelease + `
cosign() {
    [ "$1" = verify-blob ] && [ "$7" = "https://github.com/arosl/coding_agent_account_manager/.github/workflows/release.yml@refs/tags/v9.9.9-herdr.1" ] &&
        [ "$(cat "$3")" = 'fork cosign bundle' ]
}`
	env := []string{"ARCHIVE_SUM=" + sha256Hex("verified-archive")}
	stdout, stderr, code := runInstallFunc(t, env, setup, verifyHerdrRelease, "")
	if code != 0 || !strings.Contains(stdout+stderr, "Verified release signature and checksum") {
		t.Fatalf("fork release: exit %d; stdout=%s stderr=%s", code, stdout, stderr)
	}
}

// A fork release carries a cosign signature only. On a machine without
// cosign (Ubuntu 24.04 packages none), the archive's pin stands in for the
// signature; without a pin the installer still refuses, as upstream's does.
func TestArchivePinStandsInForMissingCosign(t *testing.T) {
	path := pathWithout(t, "python3", "jq", "grep", "awk", "sha256sum", "shasum", "head", "basename", "cat", "sed", "tr", "mktemp", "rm")
	setup := herdrRelease
	env := []string{"PATH=" + path, "ARCHIVE_SUM=" + sha256Hex("verified-archive")}
	body := verifyHerdrRelease

	stdout, stderr, code := runInstallFunc(t, env, setup+`
ARCHIVE_PIN=`+sha256Hex("verified-archive"), body, "")
	if code != 0 || !strings.Contains(stdout+stderr, "pin stands in for the signature") ||
		!strings.Contains(stdout+stderr, "Verified release signature and checksum") {
		t.Fatalf("pinned archive without cosign: exit %d; stdout=%s stderr=%s", code, stdout, stderr)
	}

	// Without a pin, and in CI too: upstream's installer has no checksum-only
	// fallback any more.
	for _, mode := range []string{"CI=false", "CI=true", "NONINTERACTIVE=1"} {
		stdout, stderr, code = runInstallFunc(t, append(env[:len(env):len(env)], mode), setup, body, "")
		if code == 0 || !strings.Contains(stdout+stderr, "cosign is required") {
			t.Fatalf("unpinned archive without cosign (%s): exit %d, want cosign is required; stdout=%s stderr=%s", mode, code, stdout, stderr)
		}
	}

	// The pin stands in for a missing verifier only, never for a failed
	// checksum: SHA256SUMS that does not list the archive's hash is refused.
	stdout, stderr, code = runInstallFunc(t, []string{"PATH=" + path, "ARCHIVE_SUM=" + sha256Hex("other-archive")}, setup+`
ARCHIVE_PIN=`+sha256Hex("verified-archive"), body, "")
	if code == 0 || !strings.Contains(stdout+stderr, "Checksum verification failed") {
		t.Fatalf("pinned archive, SHA256SUMS mismatch: exit %d; stdout=%s stderr=%s", code, stdout, stderr)
	}
}
