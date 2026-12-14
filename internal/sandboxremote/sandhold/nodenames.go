package sandhold

import "strings"

// nodenames.go: the names of SandHold's public node (SandHold, 2026-12-14).
// The node moved from sandhold-sb.dynv6.net to sandhold.superbased.app and
// keeps the old name as an alias: it accepts it for keys, signed device
// registrations and sign-in, but every link it makes uses the new name. A
// machine that connected under the old name keeps its saved connection and
// its device key as they are; these rules let every "is this the same
// node" check see the two names as one node.

// DefaultNodeAliases are older addresses of DefaultNode that the node still
// answers on. A saved connection or device key under one of them is the
// default node's.
var DefaultNodeAliases = []string{
	"https://sandhold-sb.dynv6.net:48000",
}

// normNode is node in NodeURL's form, or node trimmed when it is not an
// address.
func normNode(node string) string {
	if u, err := NodeURL(node); err == nil {
		return u
	}
	return strings.TrimRight(strings.TrimSpace(node), "/")
}

// IsDefaultNode reports whether node is SandHold's public node under its
// address or one of its aliases (EnvDefaultURL is not consulted: a node of
// one's own has no aliases).
func IsDefaultNode(node string) bool {
	n := normNode(node)
	if n == "" {
		return false
	}
	for _, d := range defaultNodeNames() {
		if n == d {
			return true
		}
	}
	return false
}

// defaultNodeNames is DefaultNode, then its aliases.
func defaultNodeNames() []string {
	return append([]string{DefaultNode}, DefaultNodeAliases...)
}

// NodeNames is node followed by its other names: for the default node (under
// any of its names) the rest of its names, in DefaultNode-first order; for
// any other node, node alone.
func NodeNames(node string) []string {
	n := normNode(node)
	if !IsDefaultNode(n) {
		return []string{n}
	}
	out := []string{n}
	for _, d := range defaultNodeNames() {
		if d != n {
			out = append(out, d)
		}
	}
	return out
}

// SameNodeURL reports whether a and b address the same node: the same
// address, or two names of the default node.
func SameNodeURL(a, b string) bool {
	na, nb := normNode(a), normNode(b)
	if na == "" || nb == "" {
		return false
	}
	return na == nb || (IsDefaultNode(na) && IsDefaultNode(nb))
}
