package runner

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"agentfleet/proto"
)

// maxDirtyFiles bounds the list carried in git.summary; the count of
// insertions/deletions still covers everything.
const maxDirtyFiles = 50

// GitSummary reads the repository state of dir after a turn (V0.3). It only
// runs read-only git commands with --no-optional-locks, so it never takes the
// index lock away from the agent or the user. Returns nil when dir is not a
// git work tree or git is not installed.
func GitSummary(ctx context.Context, dir string) *proto.GitSummaryBody {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	git := func(args ...string) (string, bool) {
		cmd := exec.CommandContext(ctx, "git", append([]string{"--no-optional-locks", "-C", dir}, args...)...)
		hideWindow(cmd)
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	if inside, ok := git("rev-parse", "--is-inside-work-tree"); !ok || inside != "true" {
		return nil
	}
	s := &proto.GitSummaryBody{}
	s.Branch, _ = git("rev-parse", "--abbrev-ref", "HEAD")
	s.Head, _ = git("rev-parse", "--short", "HEAD")
	if counts, ok := git("rev-list", "--left-right", "--count", "@{upstream}...HEAD"); ok {
		if f := strings.Fields(counts); len(f) == 2 {
			s.Behind, _ = strconv.Atoi(f[0])
			s.Ahead, _ = strconv.Atoi(f[1])
		}
	}
	if st, ok := git("status", "--porcelain=v1", "--untracked-files=normal"); ok && st != "" {
		for _, line := range strings.Split(st, "\n") {
			if len(line) > 3 && len(s.DirtyFiles) < maxDirtyFiles {
				s.DirtyFiles = append(s.DirtyFiles, strings.TrimSpace(line[3:]))
			}
		}
	}
	if stat, ok := git("diff", "--shortstat", "HEAD"); ok {
		s.Insertions, s.Deletions = parseShortstat(stat)
	}
	return s
}

// parseShortstat reads " 3 files changed, 10 insertions(+), 2 deletions(-)".
func parseShortstat(s string) (ins, del int) {
	for _, part := range strings.Split(s, ",") {
		f := strings.Fields(part)
		if len(f) < 2 {
			continue
		}
		n, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		switch {
		case strings.HasPrefix(f[1], "insertion"):
			ins = n
		case strings.HasPrefix(f[1], "deletion"):
			del = n
		}
	}
	return
}
