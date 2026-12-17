package policy

import (
	"reflect"
	"testing"
)

func TestClassifyGitWritesFFOnly(t *testing.T) {
	nonGating := []string{
		"git merge --ff-only origin/main",
		"git pull --ff-only",
		"git -C /other/repo pull --ff-only origin main",
		"git pull --no-ff --ff-only",
	}
	for _, line := range nonGating {
		ev := &Event{Kind: KindShellExec, Target: line, Dialect: DialectPosix}
		if got := ClassifyGitWrites(ev); len(got) != 0 {
			t.Fatalf("%q: got %+v, want no git write", line, got)
		}
	}

	gating := []struct {
		line string
		want GitWriteForm
	}{
		{"git pull", GitWriteMerge},
		{"git pull --no-ff", GitWriteMerge},
		{"git merge --ff-only --no-ff topic", GitWriteMerge},
		{"git merge --ff-only --ff topic", GitWriteMerge},
		{"git pull --rebase --ff-only", GitWriteRebase},
		{"git pull -r --ff-only", GitWriteRebase},
	}
	for _, tc := range gating {
		ev := &Event{Kind: KindShellExec, Target: tc.line, Dialect: DialectPosix}
		got := ClassifyGitWrites(ev)
		if len(got) != 1 || got[0].Form != tc.want {
			t.Fatalf("%q: got %+v, want one %s", tc.line, got, tc.want)
		}
	}
}

func TestClassifyGitWritesRebaseContinue(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{
		{"git rebase --continue", true},
		{"GIT_EDITOR=true git rebase --continue", true},
		{"git rebase --con", true},
		{"git rebase --continue --exec 'echo hi'", false},
		{"git rebase --continue -x 'echo hi'", false},
		{"git rebase --continue --skip", false},
		{"git rebase -i --continue", false},
		{"git rebase --continue main", false},
		{"git rebase main", false},
	}
	for _, tc := range cases {
		ev := &Event{Kind: KindShellExec, Target: tc.line, Dialect: DialectPosix}
		got := ClassifyGitWrites(ev)
		if len(got) != 1 || got[0].Form != GitWriteRebase || got[0].RebaseContinue != tc.want {
			t.Fatalf("%q: got %+v, want RebaseContinue=%v", tc.line, got, tc.want)
		}
	}
}

func TestQuickScanLineStaging(t *testing.T) {
	allowOther := func(d string) bool { return d == "/other" }
	cases := []struct {
		name      string
		line      string
		wantSafe  bool
		wantAll   bool
		wantUntrk bool
		wantPaths []string
	}{
		{"cd commit", "cd /other && git commit -m wip", true, false, false, nil},
		{"dash-C commit", "git -C /other commit -m wip", true, false, false, nil},
		{"cd add file commit", "cd /other && git add wiki/log.md && git commit -m docs", true, false, true, []string{"wiki/log.md"}},
		{"dash-C add and commit", "git -C /other add a.md b.md && git -C /other commit -m docs", true, false, true, []string{"a.md", "b.md"}},
		{"add -A commit", "cd /other && git add -A && git commit -m wip", true, true, true, nil},
		{"add -u commit", "cd /other && git add -u && git commit -m wip", true, true, false, nil},
		{"rebase continue", "cd /other && GIT_EDITOR=true git rebase --continue && git push", true, false, false, nil},
		{"pull ff-only then push", "cd /other && git pull --ff-only && git push", true, false, false, nil},
		{"python before commit unsafe", "cd /other && python3 gen.py && git commit -m wip", false, false, false, nil},
		{"redirect unsafe", "cd /other && echo hi > f.txt && git add f.txt && git commit -m wip", false, false, false, nil},
		{"git reset before commit unsafe", "cd /other && git reset --hard && git commit -m wip", false, false, false, nil},
		{"wrong -C dir unsafe", "git -C /third add a.md && git -C /other commit -m wip", false, false, false, nil},
		{"git add variable unsafe", "cd /other && git add $F && git commit -m wip", false, false, false, nil},
		{"GIT_DIR env unsafe", "GIT_DIR=/other/.git git commit -m wip", false, false, false, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := &Event{Kind: KindShellExec, Target: tc.line, Dialect: DialectPosix}
			all, untrk, paths, safe := QuickScanLineStaging(&MatchContext{Event: ev}, allowOther)
			if safe != tc.wantSafe || all != tc.wantAll || untrk != tc.wantUntrk || !reflect.DeepEqual(paths, tc.wantPaths) {
				t.Fatalf("got (all=%v, untrk=%v, paths=%v, safe=%v), want (all=%v, untrk=%v, paths=%v, safe=%v)",
					all, untrk, paths, safe, tc.wantAll, tc.wantUntrk, tc.wantPaths, tc.wantSafe)
			}
		})
	}
}
