//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/secdetect"
)

// security_assess_box_secrets.go is the box assessment's secrets step (W2): it
// runs on this machine, over the copy of the files the upload plan listed (and the
// files the plan kept out of the upload as credential-shaped, which never leave
// the machine), with Observer's own detectors. No engine goes into the box for it.
// The detector is trusted by its own self-test: a known synthetic secret, made
// from this run's random word, must be flagged before any result counts.

const (
	// boxSecretsMaxFile is the most bytes of one file the step reads.
	boxSecretsMaxFile = 4 << 20
	// boxSecretsFileDeadline bounds one file's scan.
	boxSecretsFileDeadline = 3 * time.Second
	// boxSecretsBudget bounds the whole step.
	boxSecretsBudget = 4 * time.Minute
)

// boxSecretsCanaryText is the synthetic secret the detector must flag: an AWS-shaped
// key made from the run's word.
func boxSecretsCanaryText(nonce string) string {
	if len(nonce) < 12 {
		return ""
	}
	return "# Observer's self-test for this run; it is never shown.\nAWS_SECRET=AKIA" + strings.ToUpper(nonce[:12]) + "WXYZ\n"
}

// runSecrets scans the files on this machine.
func (r *assessBoxRun) runSecrets(ctx context.Context) dashapi.BoxStepRaw {
	raw := dashapi.BoxStepRaw{Step: "secrets", Engine: "Observer detectors", EngineOutcome: "clean"}
	if r.scan != nil && r.scan.code == "upload_failed" && len(r.m.Files) == 0 {
		return boxNotRun("secrets", "upload_failed")
	}
	sc := secdetect.Scanner{}
	if text := boxSecretsCanaryText(r.in.Nonce); text != "" {
		res := sc.Scan(text, "canary.env", secdetect.PostWriteLimits(256))
		for _, h := range res.Hits {
			if h.Type == "aws_access_key" && h.Blocking() {
				raw.EngineCanary = true
			}
		}
	}
	raw.Ran = true
	start := time.Now()
	var paths []string
	for _, f := range r.m.Files {
		paths = append(paths, f.Path)
	}
	for _, e := range r.m.Excluded {
		if e.Reason == sandboxremote.ExcludeCredentialShape {
			paths = append(paths, e.Path)
		}
	}
	var skippedLarge, skippedBinary, incomplete int
	for _, rel := range paths {
		if ctx.Err() != nil || time.Since(start) > boxSecretsBudget {
			raw.EngineOutcome, raw.EngineReason = "unknown", "budget_exceeded"
			break
		}
		abs := filepath.Join(r.treeRoot(), filepath.FromSlash(rel))
		fi, err := os.Lstat(abs)
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if fi.Size() > boxSecretsMaxFile {
			skippedLarge++
			continue
		}
		data, err := readSecretsFile(abs)
		if err != nil {
			continue
		}
		if len(data) > 0 && strings.IndexByte(string(data[:min(len(data), 4096)]), 0) >= 0 {
			skippedBinary++
			continue
		}
		raw.Files++
		res := sc.Scan(string(data), rel, secdetect.Limits{MaxBytes: boxSecretsMaxFile, Deadline: boxSecretsFileDeadline})
		if res.Status == secdetect.StatusIncomplete {
			incomplete++
		}
		for _, h := range res.Hits {
			if !h.Blocking() {
				continue
			}
			raw.Findings = append(raw.Findings, dashapi.BoxFinding{
				Step: "secrets", Engine: "observer", RuleID: secdetect.SecretRulePrefix + h.Type, Level: "error",
				Message: "A " + h.Type + " secret is in this file.", Path: rel, Line: h.Line, CWE: []string{"CWE-798"},
			})
		}
	}
	if incomplete > 0 && raw.EngineOutcome == "clean" {
		raw.EngineOutcome, raw.EngineReason = "unknown", "scan_incomplete"
	}
	if raw.EngineOutcome == "clean" && len(raw.Findings) > 0 {
		raw.EngineOutcome = "findings"
	}
	if skippedLarge > 0 {
		raw.Notes = append(raw.Notes, strconv.Itoa(skippedLarge)+" files over 4 MiB were not read.")
	}
	if skippedBinary > 0 {
		raw.Notes = append(raw.Notes, strconv.Itoa(skippedBinary)+" binary files were not read.")
	}
	return raw
}

// readSecretsFile reads one regular file, capped.
func readSecretsFile(abs string) ([]byte, error) {
	f, err := os.Open(abs) //nolint:gosec // G304: a path the upload plan listed under the project root, lstat'd as a regular file
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, boxSecretsMaxFile+1))
}
