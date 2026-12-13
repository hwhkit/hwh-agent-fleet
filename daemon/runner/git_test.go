package runner

import (
	"context"
	"testing"
)

func TestParseShortstat(t *testing.T) {
	cases := map[string][2]int{
		" 3 files changed, 10 insertions(+), 2 deletions(-)": {10, 2},
		" 1 file changed, 1 insertion(+)":                    {1, 0},
		" 1 file changed, 4 deletions(-)":                    {0, 4},
		"":                                                   {0, 0},
	}
	for in, want := range cases {
		if i, d := parseShortstat(in); i != want[0] || d != want[1] {
			t.Errorf("%q: got %d/%d", in, i, d)
		}
	}
}

func TestGitSummaryOutsideRepo(t *testing.T) {
	if s := GitSummary(context.Background(), t.TempDir()); s != nil {
		t.Fatalf("non-repo dir must yield nil, got %+v", s)
	}
}
