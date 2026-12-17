package secassess

import (
	"strings"
	"testing"
)

// The repository address a fetch box may clone: https only, a host with no credentials,
// no query and no fragment, a path with at least an owner and a name and no parent
// step, one plain line. A trailing space or newline is trimmed, never kept.
func TestBoxRepoURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://github.com/a/b":                      true,
		"https://github.com/a/b.git":                  true,
		"https://gitlab.com/group/sub/b":              true,
		"https://github.com/a/b\n":                    true,
		"  https://github.com/a/b  ":                  true,
		"http://github.com/a/b":                       false,
		"ssh://github.com/a/b":                        false,
		"git@github.com:a/b.git":                      false,
		"file:///etc/passwd":                          false,
		"https://u:p@github.com/a/b":                  false,
		"https://u@github.com/a/b":                    false,
		"https://github.com/a/b?x=1":                  false,
		"https://github.com/a/b#frag":                 false,
		"https://github.com/../b":                     false,
		"https://github.com/a/../b":                   false,
		"https://github.com/":                         false,
		"https://github.com":                          false,
		"https://git hub.com/a/b":                     false,
		"https://github.com\\@evil.test/a":            false,
		"https://.github.com/a/b":                     false,
		"https:///a/b":                                false,
		"":                                            false,
		"https://github.com/a/b\nhttps://evil.test/x": false,
	} {
		if _, got := BoxRepoURL(raw); got != ok {
			t.Errorf("%q: accepted %v, want %v", raw, got, ok)
		}
	}
	long := "https://github.com/" + strings.Repeat("a", 400)
	if _, ok := BoxRepoURL(long); ok {
		t.Error("an address over 300 bytes was accepted")
	}
}

// The host the consent names is the lowercase host of the address the fetch would clone,
// and none for an address the rules refuse.
func TestBoxRepoHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://GitHub.com/a/b":      "github.com",
		"https://gitlab.com:8443/a/b": "gitlab.com",
		"http://github.com/a/b":       "",
		"https://u@github.com/a/b":    "",
		"":                            "",
	} {
		if got := BoxRepoHost(raw); got != want {
			t.Errorf("%q: %q, want %q", raw, got, want)
		}
	}
}

// A commit is the full 40-character lowercase hex id: a branch name, a short id, an
// uppercase id and an id with anything else in it are not one.
func TestBoxIsCommit(t *testing.T) {
	for s, want := range map[string]bool{
		strings.Repeat("a", 40):                    true,
		"0123456789abcdef0123456789abcdef01234567": true,
		strings.Repeat("a", 39):                    false,
		strings.Repeat("a", 41):                    false,
		strings.Repeat("A", 40):                    false,
		strings.Repeat("g", 40):                    false,
		"main":                                     false,
		"HEAD":                                     false,
		"":                                         false,
		strings.Repeat("a", 39) + "\n":             false,
	} {
		if got := BoxIsCommit(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}

// The scope key of a repository run names the address and the commit the person was
// shown: another address or commit is another key, a spelling of the same ones is the
// same key, and one that can never be confirmed (a refused address, a short commit) has
// none.
func TestBoxRepoScopeKey(t *testing.T) {
	sha := strings.Repeat("a", 40)
	key := BoxRepoScopeKey("https://github.com/a/b", sha)
	if !strings.HasPrefix(key, "repo:") || len(key) != len("repo:")+16 {
		t.Fatalf("key = %q", key)
	}
	if again := BoxRepoScopeKey("  https://github.com/a/b\n", strings.ToUpper(sha)); again != key {
		t.Errorf("the same repository and commit, spelled differently, got %q (want %q)", again, key)
	}
	for name, other := range map[string]string{
		"another address": BoxRepoScopeKey("https://github.com/a/c", sha),
		"another commit":  BoxRepoScopeKey("https://github.com/a/b", strings.Repeat("b", 40)),
	} {
		if other == key || other == "" {
			t.Errorf("%s: %q", name, other)
		}
	}
	for name, none := range map[string]string{
		"refused address": BoxRepoScopeKey("http://github.com/a/b", sha),
		"short commit":    BoxRepoScopeKey("https://github.com/a/b", "abc123"),
		"branch":          BoxRepoScopeKey("https://github.com/a/b", "main"),
		"empty":           BoxRepoScopeKey("", ""),
	} {
		if none != "" {
			t.Errorf("%s has a key: %q", name, none)
		}
	}
}
