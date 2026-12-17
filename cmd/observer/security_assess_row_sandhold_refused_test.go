//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// What the organization's network list refused is read from the node's own words and from
// nothing else: only a refusal with a status of the 4xx class that names the
// organization's list gives hosts (the platform's own floor, a plain error and a server
// error give none), and a host that is not a host name is not taken.
func TestSandholdOrgRefusedHostsReadsOnlyTheOrganizationsRefusal(t *testing.T) {
	ae := func(status int, msg string) error { return &sandhold.APIError{Status: status, Msg: msg} }
	if got := sandholdOrgRefusedHosts(ae(400, "network targets not allowed for this organisation: a.example, *.b.example (to fix: x)")); !slices.Equal(got, []string{"a.example", "*.b.example"}) {
		t.Errorf("hosts: %v", got)
	}
	for name, err := range map[string]error{
		"nil":            nil,
		"a platform one": ae(400, "network targets blocked by the platform floor: 169.254.169.254"),
		"a plain error":  errors.New("network targets not allowed for this organisation: a.example"),
		"a server error": ae(500, "network targets not allowed for this organisation: a.example"),
		"junk hosts":     ae(400, "network targets not allowed for this organisation: bad host!, <x>"),
		"no hosts named": ae(400, "network targets not allowed for this organisation: "),
	} {
		if got := sandholdOrgRefusedHosts(err); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A profile every host of which the organization's list refuses is not made with no hosts:
// its result carries the node's own words as a problem, the profile with no network at all
// is still made, and the command line says which profile could not be made.
func TestSandholdOfferProfilesReportsAProfileWhoseHostsAreAllRefused(t *testing.T) {
	var all []string
	for _, spec := range secassess.BoxProfileOffers() {
		all = append(all, spec.Allow...)
	}
	n := &shEdgeNode{profiles: map[string]map[string]any{}, refuse: all}
	res, err := sandholdBoxSetup{c: n.client(t)}.OfferProfiles(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		spec := ""
		for _, s := range secassess.BoxProfileOffers() {
			if s.Name == r.Name {
				spec = r.Name
				if len(s.Allow) == 0 && !r.Created {
					t.Errorf("%s reaches no host and was not made: %+v", r.Name, r)
				}
				if len(s.Allow) > 0 && (r.Created || r.Problem == "") {
					t.Errorf("%s: every host was refused, yet %+v", r.Name, r)
				}
			}
		}
		if spec == "" {
			t.Errorf("a result for a profile that is not offered: %s", r.Name)
		}
	}
	lines := strings.Join(boxProfileLines(res), "\n")
	if !strings.Contains(lines, secassess.BoxProfileRun+": could not be made.") {
		t.Errorf("lines:\n%s", lines)
	}
}
