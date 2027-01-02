package main

// provision_drive.go — first-boot zero-config (DP-06.3): when
// quickget left a <confbase>.provision.toml next to the conf and the
// VM was never provisioned, `quickemu --vm x.conf` drives the
// quickprovision pipeline instead of booting the installer
// interactively. Success falls through to the normal launch — the
// user types one command and comes back to a desktop.

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alesanfe/quickemu/tools/qelib"
)

// provisionRun seams the pipeline invocation for tests — production
// execs the sibling with stdio passthrough so the user watches the
// JSONL event stream exactly as a direct `quickprovision run` would
// print it. --conf pins the exact VM the user launched: a workdir
// scan (findVMConf's newest-conf pick) would provision whichever VM
// happened to be modified last in a dir that typically holds several.
var provisionRun = func(qp, profilePath, confPath string) int {
	cmd := exec.Command(qp, "run", "--profile", profilePath, "--conf", confPath)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Stdin = os.Stdin
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		fmt.Println("quickprovision: " + err.Error())
		return 1
	}
	return 0
}

// driveFirstBootProvision reports (rc, true) when a first-boot
// provision was driven — rc=0 means the pipeline completed and the
// caller continues into the normal launch — or (0, false) when the
// boot is an ordinary one. The drive engages only when ALL of these
// hold: the profile file exists next to the conf, no completed
// provision state exists in the VM dir, the quickprovision sibling
// resolves, and QE_PROVISION is not "off". A failed run re-drives on
// the next launch — quickprovision's own resume picks up at the
// failed step, so a retry costs the delta, not the install.
func driveFirstBootProvision() (int, bool) {
	if os.Getenv("QE_PROVISION") == "off" {
		return 0, false
	}
	confPath := cli.vmConf
	if !strings.HasSuffix(confPath, ".conf") {
		return 0, false
	}
	profilePath := strings.TrimSuffix(confPath, ".conf") + ".provision.toml"
	if st, err := os.Stat(profilePath); err != nil || st.IsDir() {
		return 0, false
	}
	// A completed run is terminal — subsequent launches boot the
	// sealed VM like any other. Missing/corrupt state means the
	// pipeline never finished: drive (resume covers the partial).
	if provisionCompleted(vmdir()) {
		return 0, false
	}
	qp, err := qelib.FindTool("quickprovision")
	if err != nil {
		fmt.Println("note: " + profilePath + " present but quickprovision is not installed — booting interactively")
		return 0, false
	}
	fmt.Println("first boot — unattended install profile detected, driving quickprovision")
	fmt.Println("(boot interactively instead: QE_PROVISION=off quickemu --vm " + confPath + ")")
	rc := provisionRun(qp, profilePath, confPath)
	if rc != 0 {
		fmt.Printf("unattended install failed (rc=%d) — evidence under %s; relaunching resumes the pipeline\n",
			rc, filepath.Join(vmdir(), ".quickprovision"))
		return rc, true
	}
	fmt.Println("unattended install complete — booting the sealed VM")
	return 0, true
}

// provisionCompleted reads the run state's terminal verdict. Only an
// explicit completed status suppresses the drive — a missing or
// unreadable file means the pipeline never finished.
func provisionCompleted(vmDir string) bool {
	b, err := os.ReadFile(filepath.Join(vmDir, ".quickprovision", "state.json"))
	if err != nil {
		return false
	}
	var st struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(b, &st) == nil && st.Status == "completed"
}
