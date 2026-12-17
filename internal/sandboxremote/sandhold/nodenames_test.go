package sandhold

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"testing"
)

// nodenames_test.go: the default node under its name and a former one (an
// alias these tests install; production has none since 2026-12-16) is one
// node; any other node is itself only.

const (
	newDefault = "https://sandhold.superbased.app:48000"
	oldDefault = "https://sandhold-old.example:48000"
	otherNode  = "https://node.example:48000"
)

// The alias the tests use; production's list is empty.
func init() { DefaultNodeAliases = []string{oldDefault} }

func TestDefaultNodeNames(t *testing.T) {
	if DefaultNode != newDefault {
		t.Fatalf("DefaultNode %s", DefaultNode)
	}
	cases := []struct {
		name      string
		node      string
		isDefault bool
		names     []string
	}{
		{"new name", newDefault, true, []string{newDefault, oldDefault}},
		{"new name, other case and a slash", "HTTPS://Sandhold.SuperBased.app:48000/", true, []string{newDefault, oldDefault}},
		{"old name", oldDefault, true, []string{oldDefault, newDefault}},
		{"old name, no scheme", "sandhold-old.example:48000", true, []string{oldDefault, newDefault}},
		{"unrelated node", otherNode, false, []string{otherNode}},
		{"the new host on another port", "https://sandhold.superbased.app", false, []string{"https://sandhold.superbased.app"}},
		{"empty", "", false, []string{""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := IsDefaultNode(c.node); got != c.isDefault {
				t.Errorf("IsDefaultNode(%q) = %v", c.node, got)
			}
			if got := NodeNames(c.node); !reflect.DeepEqual(got, c.names) {
				t.Errorf("NodeNames(%q) = %v, want %v", c.node, got, c.names)
			}
		})
	}
}

func TestSameNodeURL(t *testing.T) {
	cases := []struct {
		a, b string
		same bool
	}{
		{newDefault, newDefault, true},
		{oldDefault, newDefault, true},
		{newDefault, oldDefault + "/", true},
		{otherNode, otherNode, true},
		{otherNode, newDefault, false},
		{oldDefault, otherNode, false},
		{"", "", false},
	}
	for _, c := range cases {
		if got := SameNodeURL(c.a, c.b); got != c.same {
			t.Errorf("SameNodeURL(%q, %q) = %v", c.a, c.b, got)
		}
	}
}

// A sign-in page the node makes under its new name is its own page for a
// machine that calls it under the old name; another host never is.
func TestSameNodeAcrossNames(t *testing.T) {
	cases := []struct {
		node, page string
		same       bool
	}{
		{oldDefault, newDefault + "/app/#/device?code=BCDF-GHJK", true},
		{newDefault, oldDefault + "/app/#/device", true},
		{newDefault, newDefault + "/app/", true},
		{otherNode, otherNode + "/app/", true},
		{otherNode, newDefault + "/app/", false},
		{oldDefault, "https://sandhold.superbased.app.evil.example:48000/app/", false},
	}
	for _, c := range cases {
		if got := SameNode(c.node, c.page); got != c.same {
			t.Errorf("SameNode(%q, %q) = %v", c.node, c.page, got)
		}
	}
}

// Resolve keeps the saved key when SANDHOLD_URL names the saved node by its
// other name, and drops it for another node.
func TestResolveAcrossNames(t *testing.T) {
	saved := &Credential{URL: oldDefault, Key: "k"}
	cases := []struct {
		env, key string
	}{
		{newDefault, "k"},
		{oldDefault, "k"},
		{otherNode, ""},
	}
	for _, c := range cases {
		s, err := Resolve(saved, func(k string) (string, bool) {
			if k == EnvURL {
				return c.env, true
			}
			return "", false
		})
		if err != nil || s.Key != c.key {
			t.Errorf("SANDHOLD_URL=%s: %+v %v, want key %q", c.env, s, err, c.key)
		}
	}
}

// rewriteTo sends every request to target, whatever host the client names.
type rewriteTo string

func (r rewriteTo) RoundTrip(req *http.Request) (*http.Response, error) {
	u, _ := url.Parse(string(r))
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host = u.Scheme, u.Host
	return http.DefaultTransport.RoundTrip(req)
}

// A machine connected under the old name gets the portal link the node
// makes under its new name; a link to an unrelated host is still refused.
func TestPortalHandoffAcrossNames(t *testing.T) {
	v := loadVector(t, "portal-handoff")
	for _, c := range []struct {
		name, linkOrigin string
		ok               bool
	}{
		{"new name", newDefault, true},
		{"old name", oldDefault, true},
		{"elsewhere", otherNode, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			hc, _ := handoffNode(t, v, func(string) string { return c.linkOrigin })
			cl := NewClient(oldDefault, "k")
			cl.HTTP = &http.Client{Transport: rewriteTo(hc.URL)}
			link, err := cl.PortalHandoff(context.Background(), "", "Observer")
			if (err == nil) != c.ok {
				t.Fatalf("link %+v err %v", link, err)
			}
			if c.ok && link.URL != c.linkOrigin+"/app/#/handoff?code="+testHandoffCode {
				t.Errorf("link %s", link.URL)
			}
		})
	}
}
