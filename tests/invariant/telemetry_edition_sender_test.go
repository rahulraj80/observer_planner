package invariant

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/components"
)

// telemetry_edition_sender_test.go pins the fork delta of Rahul's ruling
// (2026-12-14, decision baseline-telemetry-default-everywhere): every edition
// ships the usage telemetry sender, so baseline telemetry is on by default in
// every edition, not only the ones that keep Cloud Intelligence. Upstream
// builds the sender (cmd/observer/telemetry_cloudlane.go) only without
// sbo_omit_cloud_intelligence and swaps in an omit stub; the minimal and
// managed editions omit Cloud Intelligence, so they had no sender. Here the
// lane's files carry no build tag and its cloud packages are core.
//
// An upstream sync that brings the tag or the stub back fails here.

// telemetrySenderFiles are the files of the telemetry sender and its lane
// (the person's own data actions, linking, view tokens, the 1.49.1 record
// clean-up): every edition compiles all of them.
var telemetrySenderFiles = []string{
	"telemetry_cloudlane.go",
	"telemetry_cloudcmd.go",
	"telemetry_legacykey.go",
	"telemetry_link_cloud.go",
	"telemetry_view_cloud.go",
}

// telemetrySenderPackages are the packages the cloud telemetry lane needs.
var telemetrySenderPackages = []string{
	"internal/telemetry",
	"internal/telemetry/reporterhttp",
	"internal/cloudgateway",
	"internal/cloudclient",
	"internal/cloudpop",
	"internal/cloudcred",
}

func TestEveryEditionLinksTheTelemetrySender(t *testing.T) {
	toolchainTest(t)
	root := repoRoot(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go tool not on PATH")
	}
	for _, d := range components.Distros() {
		tags := strings.Join(components.DistroTags(d), ",")
		t.Run(string(d), func(t *testing.T) {
			args := []string{"list", "-f", "{{join .GoFiles \" \"}}"}
			if tags != "" {
				args = append(args, "-tags", tags)
			}
			args = append(args, "./cmd/observer")
			cmd := exec.Command(goBin, args...)
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOFLAGS=")
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
			}
			files := map[string]bool{}
			for _, f := range strings.Fields(string(out)) {
				files[f] = true
			}
			for _, f := range telemetrySenderFiles {
				if !files[f] {
					t.Errorf("the %s edition (tags %q) does not compile cmd/observer/%s: every edition ships the telemetry sender (2026-12-14 ruling)", d, tags, f)
				}
			}
			for f := range files {
				if strings.HasPrefix(f, "telemetry_") && strings.HasSuffix(f, "_omit.go") {
					t.Errorf("the %s edition compiles %s, a telemetry omit stub: the sender must be the real one", d, f)
				}
			}
			g := goListDeps(t, "cmd/observer", "linux", tags)
			for _, p := range telemetrySenderPackages {
				if !g.hasRel(p) {
					t.Errorf("the %s edition does not link %s, which the telemetry sender needs", d, p)
				}
			}
		})
	}
	// The packages the sender needs belong to no component an edition can
	// compile out.
	for _, c := range components.ForBinary(components.BinaryNode) {
		for _, owned := range c.Packages {
			for _, p := range telemetrySenderPackages {
				if owned == p {
					t.Errorf("component %s owns %s, which the telemetry sender needs: it must stay core so every edition links it", c.ID, p)
				}
			}
		}
	}
}
